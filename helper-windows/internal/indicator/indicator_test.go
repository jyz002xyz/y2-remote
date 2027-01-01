package indicator

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSign struct {
	missing, repaired atomic.Bool
	delay             time.Duration // of the answer
}

var errHidden = errors.New("hidden")

func (f *fakeSign) Check() (bool, error) {
	time.Sleep(f.delay)
	if f.missing.Load() {
		return false, errHidden
	}
	return f.repaired.Load(), nil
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
	// (counted from the last look before, and a timer on Windows can be about 16 ms apart)
	if d := time.Since(at); d < grace*3/4 {
		t.Errorf("ended after %v, before the grace period of %v", d, grace)
	}

	// put right every time, and hidden again
	var again fakeSign
	again.repaired.Store(true)
	_, done = start(&again, &paused)
	ended(done, errRepaired)

	// put right now and then is fine
	var moved fakeSign
	cancel, done = start(&moved, &paused)
	for range 6 {
		moved.repaired.Store(true)
		running(done, grace/4)
		moved.repaired.Store(false)
		running(done, grace/4)
	}
	cancel()
	ended(done, nil)

	// the time before another desktop came to the front still counts after it
	var blink fakeSign
	blink.missing.Store(true)
	_, done = start(&blink, &paused)
	at = time.Now()
	var visible time.Duration
	for stop := false; !stop; {
		paused.Store(false)
		select {
		case err := <-done:
			if !errors.Is(err, errHidden) {
				t.Fatal(err)
			}
			stop = true
		case <-time.After(grace / 4):
			visible += grace / 4
			paused.Store(true)
			time.Sleep(grace / 4)
		}
		if visible > 4*grace {
			t.Fatal("did not end although the sign was missing all the time")
		}
	}
	paused.Store(false)

	// an answer that takes long counts from the last good look
	slow := fakeSign{delay: grace / 2}
	slow.missing.Store(true)
	at = time.Now()
	_, done = start(&slow, &paused)
	ended(done, errHidden)
	if d := time.Since(at); d > grace*7/4 {
		t.Errorf("ended after %v", d)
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
