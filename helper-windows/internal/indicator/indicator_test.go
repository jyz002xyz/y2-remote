package indicator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSign struct{ missing atomic.Bool }

var errHidden = errors.New("hidden")

func (f *fakeSign) Check() error {
	if f.missing.Load() {
		return errHidden
	}
	return nil
}
func (f *fakeSign) Close() {}

func TestWatch(t *testing.T) {
	const every, grace = time.Millisecond, 100 * time.Millisecond
	start := func(s *fakeSign, paused *atomic.Bool) (context.CancelFunc, <-chan error) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		done := make(chan error, 1)
		go func() { done <- Watch(ctx, s, paused.Load, every, grace) }()
		return cancel, done
	}
	running := func(done <-chan error, d time.Duration) {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("ended: %v", err)
		case <-time.After(d):
		}
	}
	ended := func(done <-chan error, want error) {
		t.Helper()
		select {
		case err := <-done:
			if !errors.Is(err, want) {
				t.Fatalf("got %v, want %v", err, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("did not end")
		}
	}

	var s fakeSign
	var paused atomic.Bool
	cancel, done := start(&s, &paused)
	running(done, 2*grace)
	cancel()
	ended(done, nil)

	// missing for too long, but not while another desktop is in front
	paused.Store(true)
	s.missing.Store(true)
	_, done = start(&s, &paused)
	running(done, 3*grace)
	at := time.Now()
	paused.Store(false)
	ended(done, errHidden)
	if d := time.Since(at); d < grace {
		t.Errorf("ended after %v, before the grace period of %v", d, grace)
	}
}

func TestTexts(t *testing.T) {
	for _, ja := range []bool{false, true} {
		if x := texts(ja); x.Shared == "" || x.Stop == "" || x.Title == "" {
			t.Errorf("Japanese %v: %+v", ja, x)
		}
	}
	if texts(true) == texts(false) {
		t.Error("no translation")
	}
}
