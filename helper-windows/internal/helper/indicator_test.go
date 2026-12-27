package helper

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/indicator"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeSign stands for the window. press is its button.
type fakeSign struct {
	press  func()
	broken atomic.Bool
	closed atomic.Bool
}

func (f *fakeSign) Check() (bool, error) {
	if f.broken.Load() {
		return false, errors.New("covered")
	}
	return false, nil
}
func (f *fakeSign) Close() { f.closed.Store(true) }

// signs opens fakeSigns; fail makes the next ones fail to open, broken makes them impossible to see.
type signs struct {
	mu           sync.Mutex
	all          []*fakeSign
	fail, broken bool
}

func (s *signs) open(stop func()) (indicator.Sign, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return nil, errors.New("no window")
	}
	f := &fakeSign{press: stop}
	f.broken.Store(s.broken)
	s.all = append(s.all, f)
	return f, nil
}

func (s *signs) last() *fakeSign {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all[len(s.all)-1]
}

func (s *signs) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.all)
}

func signRig(t *testing.T, sg *signs, mod func(*Config)) *rig {
	return newRig(t, func(c *Config) {
		c.Indicator = sg.open
		c.SignEvery, c.SignGrace = 5*time.Millisecond, 60*time.Millisecond
		if mod != nil {
			mod(c)
		}
	})
}

// The button stops sharing: capture_closed once, no input after it, and the third time in a row sharing is refused for a
// while.
func TestStoppedAtTheComputer(t *testing.T) {
	sg := &signs{}
	r := signRig(t, sg, nil)
	if !r.gw.Remote().Has(ipc.CapCaptureRecreate) {
		t.Fatalf("capabilities %v", r.gw.Remote().Capabilities)
	}
	for i, want := range []string{ipc.CaptureClosedExternal, ipc.CaptureClosedExternal, ipc.CaptureClosedRepeated} {
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		r.send(&ipc.Key{Code: "KeyA", Down: true})
		r.counts()
		if sg.count() != i+1 || sg.last().closed.Load() {
			t.Fatalf("%d signs, the last one closed %v", sg.count(), sg.last().closed.Load())
		}
		sg.last().press()
		sg.last().press() // pressed twice: told once
		if c := r.expect(ipc.CtrlCaptureClosed); c.Reason != want {
			t.Fatalf("stop %d: %q, want %q", i, c.Reason, want)
		}
		if !sg.last().closed.Load() {
			t.Fatal("the sign is still there")
		}
		sent := r.sender.take()
		if n := len(sent); n < 2 { // the held key was released
			t.Fatalf("sent %+v", sent)
		}
		r.send(&ipc.Key{Code: "KeyB", Down: true})
		r.send(&ipc.Text{Text: "x"})
		r.counts()
		if got := r.sender.take(); len(got) != 0 {
			t.Fatalf("input after the stop: %+v", got)
		}
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if c := r.expect(ipc.CtrlCaptureClosed); c.Reason != ipc.CaptureClosedRepeated || sg.count() != 3 {
		t.Fatalf("%q with %d signs", c.Reason, sg.count())
	}
}

// The limit is over after its time, and stops further apart do not count together.
func TestExternalCloseLimit(t *testing.T) {
	h := New(Config{})
	now := time.Unix(1000, 0)
	h.now = func() time.Time { return now }
	for range 5 {
		if h.recordExternalClose() || h.recreateBlocked() {
			t.Fatal("limited although the stops are far apart")
		}
		now = now.Add(externalCloseWindow/2 + time.Second)
	}
	now = now.Add(externalCloseWindow)
	if h.recordExternalClose() || h.recordExternalClose() || !h.recordExternalClose() || !h.recreateBlocked() {
		t.Fatal("not limited at the third stop")
	}
	now = now.Add(externalCloseWindow)
	if h.recreateBlocked() {
		t.Fatal("still limited")
	}
}

// Typing a long text ends when the button is pressed.
func TestStopWhileTyping(t *testing.T) {
	sg := &signs{}
	r := signRig(t, sg, func(c *Config) { c.UnicodePace = 20 * time.Millisecond })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	r.sender.take()
	r.send(&ipc.Text{Text: longText})
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	sg.last().press()
	r.expect(ipc.CtrlCaptureClosed)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("stopped after %v", d)
	}
	if n := len(r.sender.take()); n == 0 || n > 60 {
		t.Fatalf("%d events", n)
	}
}

// Without the sign the screen is not shared at all.
func TestNoSignNoSharing(t *testing.T) {
	for name, sg := range map[string]*signs{"no window": {fail: true}, "not visible": {broken: true}} {
		t.Run(name, func(t *testing.T) {
			r := signRig(t, sg, func(c *Config) { c.InputDesktopSecure = func() (bool, bool) { return false, true } })
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
			r.expect(ipc.CtrlCaptureClosed)
			for _, m := range r.skipped {
				if _, ok := m.(*ipc.VideoFrame); ok {
					t.Fatal("video without the sign")
				}
			}
			if sg.count() > 0 && !sg.last().closed.Load() {
				t.Fatal("the sign was left open")
			}
			r.send(&ipc.Key{Code: "KeyA", Down: true})
			r.counts()
			if got := r.sender.take(); len(got) != 0 {
				t.Fatalf("input without sharing: %+v", got)
			}
		})
	}
}

// Sharing ends when the sign is gone, but not while the lock screen or a UAC prompt is in front.
func TestSignGone(t *testing.T) {
	sg := &signs{broken: true}
	var locked atomic.Bool
	locked.Store(true)
	r := signRig(t, sg, func(c *Config) { c.InputDesktopSecure = func() (bool, bool) { return locked.Load(), true } })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart}) // starts on the lock screen, where the sign cannot be seen
	time.Sleep(200 * time.Millisecond)
	r.counts()
	for _, m := range r.skipped {
		if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlCaptureClosed {
			t.Fatal("stopped on the lock screen")
		}
	}
	sg.last().broken.Store(false)
	locked.Store(false)
	time.Sleep(100 * time.Millisecond)
	if sg.last().closed.Load() {
		t.Fatal("stopped with the sign in view")
	}
	sg.last().broken.Store(true)
	r.expect(ipc.CtrlCaptureClosed)
	if !sg.last().closed.Load() {
		t.Fatal("the sign was left open")
	}
}

// capture_stop and the end of the connection take the sign away without capture_closed.
func TestSignEndsWithSharing(t *testing.T) {
	sg := &signs{}
	r := signRig(t, sg, nil)
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	r.counts()
	if !sg.last().closed.Load() {
		t.Fatal("open after capture_stop")
	}
	sg.last().press() // too late: nothing happens
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	if sg.count() != 2 || sg.last().closed.Load() {
		t.Fatal("no new sign")
	}
	r.gw.Close()
	select {
	case <-r.done:
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not end")
	}
	if !sg.last().closed.Load() {
		t.Fatal("open after the connection ended")
	}
}

// The SYSTEM helper opens no windows.
func TestSecureHelperHasNoSign(t *testing.T) {
	sg := &signs{}
	if h := New(Config{Secure: true, Indicator: sg.open}); h.cfg.Indicator != nil {
		t.Fatal("the secure helper has a sign")
	}
}

const longText = "The quick brown fox jumps over the lazy dog. The quick brown fox jumps over the lazy dog. " +
	"The quick brown fox jumps over the lazy dog. The quick brown fox jumps over the lazy dog."
