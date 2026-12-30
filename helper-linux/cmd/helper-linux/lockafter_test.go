package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeDesk is a desktop that can be locked.
type fakeDesk struct {
	mu      sync.Mutex
	lock    *fakeLock
	idle    time.Duration
	seated  bool
	seatErr error
	fail    int // Lock fails this many times
	hintErr error
	dark    bool // the screen is dark but not locked, until Lock
	ignored bool // GNOME says yes and does nothing
	locks   int  // calls of Lock
	restart bool
	jobErr  error

	later    [][]string // calls of Later
	laterErr error
}

func (d *fakeDesk) Restarting(context.Context) (bool, error) { return d.restart, d.jobErr }
func (d *fakeDesk) Later(_ context.Context, args ...string) error {
	d.later = append(d.later, args)
	return d.laterErr
}

func (d *fakeDesk) Lock(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.locks++
	if d.locks <= d.fail {
		return errors.New("no answer")
	}
	if !d.ignored {
		d.dark = false
		d.lock.set(scene.Locked)
	}
	return nil
}
func (d *fakeDesk) Locked(ctx context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hintErr == nil && !d.dark && d.lock.Read(ctx) == scene.Locked, d.hintErr
}
func (d *fakeDesk) Idle(context.Context) (time.Duration, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.idle, nil
}
func (d *fakeDesk) Seated(context.Context) (bool, error) { return d.seated, d.seatErr }
func (d *fakeDesk) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.locks
}

func newLockEnv(t *testing.T, mode string, d *fakeDesk) *serveEnv {
	t.Helper()
	delay, retry, settle, grace := lockDelay, lockRetry, lockSettle, lockGrace
	lockDelay, lockRetry, lockSettle, lockGrace = 150*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { lockDelay, lockRetry, lockSettle, lockGrace = delay, retry, settle, grace }) // after the connection has ended
	d.lock = &fakeLock{l: scene.Unlocked}
	e := newServeEnv(t)
	t.Cleanup(func() { e.h.lockAtExit() })
	e.h.after.mode, e.h.after.desk = mode, d
	e.h.openLock = func() scene.LockSource { return d.lock }
	return e
}

func (e *serveEnv) logged(what string) {
	e.t.Helper()
	for end := time.Now().Add(5 * time.Second); !strings.Contains(e.logs.String(), what); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			e.t.Fatalf("not logged: %s\n%s", what, e.logs.String())
		}
	}
}

func TestLockAfterUse(t *testing.T) {
	long := time.Hour
	for _, c := range []struct {
		name  string
		mode  string
		desk  *fakeDesk
		locks int
		log   string
	}{
		{"headless", lockHeadless, &fakeDesk{idle: 0}, 1, "locked the desktop after use"},
		{"any, headless", lockAny, &fakeDesk{idle: 0}, 1, "locked the desktop after use"},
		{"any, in front of the machine", lockAny, &fakeDesk{seated: true, idle: long}, 1, "locked the desktop after use"},
		{"headless does not lock out", lockHeadless, &fakeDesk{seated: true, idle: long}, 0, "only a headless session"},
		{"not certain: as in front of the machine", lockHeadless, &fakeDesk{seatErr: errors.New("no logind"), idle: long}, 0, "cannot tell whether this is a headless session"},
		{"no answer at first", lockHeadless, &fakeDesk{fail: 2}, 3, "locked the desktop after use"},
		{"logind does not say", lockHeadless, &fakeDesk{hintErr: errors.New("no logind")}, 1, "locked the desktop after use"},
		{"locking is switched off", lockHeadless, &fakeDesk{ignored: true}, lockTries, "GNOME did not lock"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := c.desk
			e := newLockEnv(t, c.mode, d)
			e.start()
			e.send(ipc.CtrlCaptureStop)
			e.logged(c.log)
			for end := time.Now().Add(3 * time.Second); d.count() < c.locks && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			}
			time.Sleep(lockDelay)
			if d.count() != c.locks {
				t.Errorf("%d locks, want %d", d.count(), c.locks)
			}
		})
	}
}

// Someone who sat down at the machine after the device had left is not locked out of it
func TestLockAfterUseSparesTheUser(t *testing.T) {
	d := &fakeDesk{seated: true, idle: time.Second}
	e := newLockEnv(t, lockAny, d)
	e.h.after.left = time.Now()
	if e.h.lockNow(time.Now().Add(-time.Minute)); d.count() != 0 {
		t.Error("locked although the computer is being used")
	}
	d.idle = time.Minute - idleSlack/2 // only what the device let go of
	if e.h.lockNow(time.Now().Add(-time.Minute)); d.count() != 1 {
		t.Error("not locked")
	}
	// In a headless session there is nobody else
	h := &fakeDesk{idle: time.Second}
	e = newLockEnv(t, lockHeadless, h)
	if e.h.lockNow(time.Now().Add(-time.Minute)); h.count() != 1 {
		t.Error("headless: not locked")
	}
}

func TestLockAfterUseOff(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockOff, d)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.logged("screen sharing session ended")
	e.gw.Close()
	<-e.done
	e.h.lockAtExit()
	time.Sleep(2 * lockDelay)
	if d.count() != 0 || e.h.after.timer != nil {
		t.Error("locked although it is off")
	}
}

// A device that comes back in time finds the desktop as it was; one that cannot start sharing does not count
func TestLockAfterUseComesBack(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.start()
	time.Sleep(2 * lockDelay)
	if d.count() != 0 {
		t.Fatal("locked while a device is connected")
	}
	e.send(ipc.CtrlCaptureStop)
	e.logged("reason=capture_stop")
	e.opener.mu.Lock()
	e.opener.err = errors.New("broken")
	e.opener.mu.Unlock()
	e.send(ipc.CtrlCaptureStart)
	e.logged("cannot start the screen sharing session")
	e.logged("locked the desktop after use")
}

// Stopped on the host, by a button or because a monitor went away: locked too, except under the hands of someone there
func TestLockAfterUseStoppedOnHost(t *testing.T) {
	for _, d := range []*fakeDesk{{}, {seated: true, idle: time.Hour}} {
		e := newLockEnv(t, lockAny, d)
		e.start()
		e.closeOutside()
		e.logged("locked the desktop after use")
	}
	// The device came back in time, but sharing was stopped while it started
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.logged("reason=capture_stop")
	e.opener.mu.Lock()
	e.opener.err = backend.ErrClosedOutside
	e.opener.mu.Unlock()
	e.send(ipc.CtrlCaptureStart)
	e.waitFor(ipc.CtrlCaptureClosed)
	e.logged("locked the desktop after use")
}

// A screen that is only dark is not locked, although the scene says so; a locked one is left alone
func TestLockAfterUseDarkScreen(t *testing.T) {
	d := &fakeDesk{dark: true}
	e := newLockEnv(t, lockHeadless, d)
	d.lock.set(scene.Locked)
	if e.h.lockNow(time.Now()); d.count() != 1 {
		t.Error("a dark screen was taken for a locked one")
	}
	if e.h.lockNow(time.Now()); d.count() != 1 {
		t.Error("locked twice")
	}
}

// A helper that ends without the lock leaves a note for the next one
func TestLockAfterUseNote(t *testing.T) {
	there := func(e *serveEnv) bool { _, err := os.Lstat(e.h.after.note); return err == nil }
	note := filepath.Join(t.TempDir(), "lock-due")

	// It is there while a device is connected, and until the lock
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	e.h.after.note = note
	e.start()
	e.logged("screen sharing session started")
	for end := time.Now().Add(5 * time.Second); !there(e) && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if !there(e) {
		t.Fatal("no note")
	}
	e.send(ipc.CtrlCaptureStop)
	e.logged("locked the desktop after use")
	for end := time.Now().Add(5 * time.Second); there(e) && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if there(e) {
		t.Fatal("the note is still there after the lock")
	}

	// The next helper: locks, or forgets it when that is off
	for mode, locks := range map[string]int{lockHeadless: 1, lockOff: 0} {
		d = &fakeDesk{}
		e = newLockEnv(t, mode, d)
		e.h.after.note = note
		e.h.lockOwed() // nothing there: nothing happens
		if e.h.after.timer != nil {
			t.Fatal("a lock is due without a note")
		}
		e.h.keepNote(time.Time{})
		e.h.lockOwed()
		time.Sleep(3 * lockDelay)
		if d.count() != locks || there(e) {
			t.Errorf("%s: %d locks, note %v", mode, d.count(), there(e))
		}
	}

	// Ended with a device connected: the desktop in front of the machine is not locked under it if there will be a next
	// helper that knows about it. Any other is locked
	gone := filepath.Join(t.TempDir(), "gone", "lock-due")
	for _, c := range []struct {
		desk *fakeDesk
		note string
		wait bool
	}{
		{&fakeDesk{seated: true, restart: true}, note, true},
		{&fakeDesk{seatErr: errors.New("no logind"), restart: true}, note, true},
		{&fakeDesk{restart: true}, note, false},
		{&fakeDesk{seated: true}, note, false},
		{&fakeDesk{seated: true, restart: true, jobErr: errors.New("no systemd")}, note, false},
		{&fakeDesk{seated: true, restart: true}, gone, false},
	} {
		d = c.desk
		d.idle = time.Hour
		e = newLockEnv(t, lockAny, d)
		e.h.after.note = c.note
		ctx, stop := context.WithCancel(context.Background())
		e.ctx = ctx
		e.gw.Close()
		<-e.done
		e.connect()
		e.start()
		stop()
		<-e.done
		e.h.lockAtExit()
		if (d.count() == 0) != c.wait || there(e) != c.wait {
			t.Errorf("%+v: %d locks, note %v", c, d.count(), there(e))
		}
		e.h.dropNote()
	}
}

// The order in which the gateway and the helper end does not matter: after "systemctl --user restart" of both, the gateway
// may have told the helper that the last device left, or may be gone, before the helper itself is told to end
func TestLockAfterUseGatewayEndsFirst(t *testing.T) {
	for name, leave := range map[string]func(*serveEnv){
		"told":    func(e *serveEnv) { e.send(ipc.CtrlCaptureStop) },
		"cut off": func(e *serveEnv) { e.gw.Close() },
	} {
		for _, c := range []struct {
			what string
			mode string
			desk *fakeDesk
			wait bool // for the next helper
		}{
			{"in front of the machine, restarted", lockAny, &fakeDesk{seated: true, restart: true}, true},
			{"not certain, restarted", lockAny, &fakeDesk{seatErr: errors.New("no logind"), restart: true}, true},
			{"in front of the machine, stopped", lockAny, &fakeDesk{seated: true}, false},
			{"in front of the machine, no systemd", lockAny, &fakeDesk{seated: true, restart: true, jobErr: errors.New("no systemd")}, false},
			{"in front of the machine, restarted, nothing watches", lockAny, &fakeDesk{seated: true, restart: true, laterErr: errors.New("no")}, false},
			{"headless, restarted", lockAny, &fakeDesk{restart: true}, false},
			{"headless only, restarted", lockHeadless, &fakeDesk{restart: true}, false},
		} {
			t.Run(name+", "+c.what, func(t *testing.T) {
				d := c.desk
				d.idle = time.Hour
				e := newLockEnv(t, c.mode, d)
				lockDelay = time.Hour
				e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
				e.start()
				before := time.Now()
				leave(e)
				e.logged("screen sharing session ended")
				e.gw.Close()
				<-e.done
				time.Sleep(20 * time.Millisecond)
				end := time.Now()
				e.h.lockAtExit()
				_, left, note := readNote(e.h.after.note)
				if (d.count() == 0) != c.wait || note != c.wait {
					t.Fatalf("%d locks, note %v", d.count(), note)
				}
				if !c.wait {
					return
				}
				if left.Before(before.Round(0)) || left.After(end) {
					t.Errorf("the note says that the device left at %v, want from %v to %v", left, before, end)
				}
				if want := []string{lockWatchArg, strings.TrimSuffix(e.h.after.note, lockNoteSuffix)}; len(d.later) != 1 || !slices.Equal(d.later[0], want) {
					t.Errorf("started %q to watch, want %q", d.later, want)
				}
				// The next helper goes on with the same minute, and locks when it is over
				next := newLockEnv(t, c.mode, d)
				next.h.after.note = e.h.after.note
				next.h.lockOwed()
				if d.count() != 0 {
					t.Error("locked before the minute was over")
				}
				next.logged("locked the desktop after use")
			})
		}
	}
}

// After the lock, the end of the helper changes nothing: someone may have unlocked the desktop
func TestLockAfterUseThenEnds(t *testing.T) {
	d := &fakeDesk{seated: true, restart: true, idle: time.Hour}
	e := newLockEnv(t, lockAny, d)
	e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.logged("locked the desktop after use")
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if _, _, note := readNote(e.h.after.note); !note {
			break
		}
	}
	d.lock.set(scene.Unlocked)
	e.h.lockAtExit()
	if _, _, note := readNote(e.h.after.note); d.count() != 1 || note || len(d.later) != 0 {
		t.Errorf("%d locks, note %v, watching %q", d.count(), note, d.later)
	}
}

// The next helper never gets to run: what watches locks, a little after the minute. It leaves the desktop alone if a
// helper has taken over
func TestLockWatch(t *testing.T) {
	newLockEnv(t, lockOff, &fakeDesk{}) // short times
	log := slog.New(slog.DiscardHandler)
	for _, c := range []struct {
		what  string
		idle  time.Duration
		next  func(h *helper, sock string) // while it waits
		locks int
		note  bool
	}{
		{"no next helper", time.Hour, func(*helper, string) {}, 1, false},
		{"the clock was set back", time.Hour, func(*helper, string) {}, 1, false},
		{"someone uses the machine", 0, func(*helper, string) {}, 0, false},
		{"the next helper did it", time.Hour, func(h *helper, _ string) { h.dropNote() }, 0, false},
		{"a device is connected again", time.Hour, func(h *helper, _ string) { h.keepNote(time.Time{}) }, 0, true},
		{"a device was connected again", time.Hour, func(h *helper, _ string) { h.keepNote(time.Now()) }, 0, true},
		{"the next helper is at it", time.Hour, func(_ *helper, sock string) {
			l, err := ipc.Listen(sock)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { l.Close() })
		}, 0, true},
	} {
		sock := filepath.Join(t.TempDir(), "s")
		d := &fakeDesk{seated: true, idle: c.idle, lock: &fakeLock{l: scene.Unlocked}}
		h := &helper{log: log, after: afterUse{mode: lockAny, note: lockNote(sock)}}
		left := time.Now()
		h.keepNote(left)
		if c.idle == 0 { // longer ago than idleSlack
			left = left.Add(-idleSlack - time.Second)
			h.keepNote(left)
		}
		if c.what == "the clock was set back" {
			h.keepNote(left.Add(time.Hour))
		}
		time.AfterFunc(lockDelay/3, func() { c.next(h, sock) })
		done := make(chan struct{})
		ready := make(chan struct{}, 1)
		go func() { lockWatch(log, d, sock, func() error { ready <- struct{}{}; return nil }); close(done) }()
		select {
		case <-ready:
		case <-done:
			t.Errorf("%s: ended without saying that it is ready", c.what)
		}
		if c.idle != 0 {
			time.Sleep(lockDelay)
			if d.count() != 0 {
				t.Errorf("%s: locked before the next helper would have", c.what)
			}
		}
		<-done
		if _, _, note := readNote(lockNote(sock)); d.count() != c.locks || note != c.note {
			t.Errorf("%s: %d locks, note %v", c.what, d.count(), note)
		}
	}
	d := &fakeDesk{seated: true, idle: time.Hour, lock: &fakeLock{l: scene.Unlocked}}
	said := false
	if lockWatch(log, d, filepath.Join(t.TempDir(), "s"), func() error { said = true; return nil }); d.count() != 0 || said {
		t.Error("locked, or said that it is ready, without a note")
	}
}

// What is stuck when the helper ends does not keep the desktop open: main waits only so long, and then the desktop is
// locked although it is not known yet that no device is left
func TestLockAfterUseStuck(t *testing.T) {
	const closing, opening = "closing the session", "opening one for a device that came back"
	for _, c := range []struct {
		what, mode string
		desk       *fakeDesk
		wait       bool // for the next helper
	}{
		{closing, lockHeadless, &fakeDesk{}, false},
		{closing, lockHeadless, &fakeDesk{restart: true}, false},
		{closing, lockAny, &fakeDesk{seated: true}, false},
		{closing, lockAny, &fakeDesk{seated: true, restart: true}, true},
		{opening, lockHeadless, &fakeDesk{}, false},
		{opening, lockAny, &fakeDesk{seated: true}, false},
		{opening, lockAny, &fakeDesk{seated: true, restart: true}, true},
	} {
		d := c.desk
		e := newLockEnv(t, c.mode, d)
		lockDelay = time.Hour
		e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
		ctx, stop := context.WithCancel(context.Background())
		e.ctx = ctx
		e.gw.Close()
		<-e.done
		e.connect()
		e.start()
		e.waitFor(ipc.CtrlScrollPref) // sent after the start has been noted
		hold := make(chan struct{})
		if c.what == closing {
			s := e.opener.last()
			s.mu.Lock()
			s.hold = hold
			s.mu.Unlock()
		} else {
			e.send(ipc.CtrlCaptureStop)
			e.logged("screen sharing session ended")
			e.opener.mu.Lock()
			e.opener.hold = hold
			e.opener.mu.Unlock()
			due := func() bool { e.h.after.mu.Lock(); defer e.h.after.mu.Unlock(); return e.h.after.timer != nil }
			for !due() {
				time.Sleep(time.Millisecond)
			}
			e.send(ipc.CtrlCaptureStart)
			for due() {
				time.Sleep(time.Millisecond)
			}
		}
		stop()
		select {
		case <-e.done:
			t.Fatalf("%s: not stuck", c.what)
		case <-time.After(20 * time.Millisecond):
		}
		check := func(when string) {
			t.Helper()
			if _, _, note := readNote(e.h.after.note); (d.count() == 0) != c.wait || note != c.wait {
				t.Errorf("%s, %s, seated %v, restart %v, %s: %d locks, note %v", c.what, c.mode, d.seated, d.restart, when, d.count(), note)
			}
		}
		e.h.lockAtExit()
		check("at the end")
		close(hold) // it comes loose while the helper is still ending: nothing changes any more
		<-e.done
		check("after it came loose")
	}
}

// The minute goes on in the next helper, and what could not be locked is still due
func TestLockAfterUseNoteTime(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	lockDelay = time.Hour
	e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
	e.h.deviceLeft()
	if mode, left, ok := readNote(e.h.after.note); !ok || mode != lockHeadless || !left.Equal(e.h.after.left.Round(0)) {
		t.Errorf("read back: %q %v %v, want %v", mode, left, ok, e.h.after.left)
	}
	e.h.deviceCame()
	e.h.keepNote(time.Now().Add(-59 * time.Minute))
	if e.h.lockOwed(); d.count() != 0 {
		t.Error("locked before the time")
	}
	e.h.deviceCame()
	e.h.keepNote(time.Now().Add(-2 * time.Hour))
	e.h.lockOwed()
	e.logged("locked the desktop after use")
	e.h.keepNote(time.Now().Add(time.Hour)) // the clock was set back
	if _, left, _ := readNote(e.h.after.note); left.After(time.Now()) {
		t.Error("left in the future")
	}

	for name, d := range map[string]*fakeDesk{
		"GNOME did not lock":                             {ignored: true},
		"cannot tell whether this is a headless session": {seatErr: errors.New("no logind")},
	} {
		e := newLockEnv(t, lockHeadless, d)
		e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
		e.h.deviceLeft()
		for end := time.Now().Add(5 * time.Second); strings.Count(e.logs.String(), name) < lockTries; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: not tried %d times", name, lockTries)
			}
		}
		time.Sleep(2 * lockSettle)
		if _, _, ok := readNote(e.h.after.note); !ok {
			t.Errorf("%s: the note is gone", name)
		}
	}
}

// A helper that cannot start does what the one before it left to it, unless that one is still there
func TestLockInstead(t *testing.T) {
	newLockEnv(t, lockOff, &fakeDesk{}) // short times
	sock := filepath.Join(t.TempDir(), "s")
	log := slog.New(slog.DiscardHandler)
	d := &fakeDesk{seated: true, idle: time.Hour, lock: &fakeLock{l: scene.Unlocked}}
	h := &helper{log: log, after: afterUse{mode: lockAny, note: lockNote(sock)}}
	if lockInstead(log, d, sock); d.count() != 0 {
		t.Error("locked without a note")
	}
	h.keepNote(time.Time{})
	l, err := ipc.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	if lockInstead(log, d, sock); d.count() != 0 {
		t.Error("locked under a helper that is running")
	}
	if lockInstead(log, d, sock+"2"); d.count() != 0 {
		t.Error("a helper on another socket in the same directory locked for this one")
	}
	l.Close()
	if lockInstead(log, d, sock); d.count() != 1 {
		t.Errorf("%d locks", d.count())
	}
	if _, _, ok := readNote(lockNote(sock)); ok {
		t.Error("the note is still there")
	}
	h.after.mode = lockHeadless
	h.keepNote(time.Time{})
	d.lock.set(scene.Unlocked)
	if lockInstead(log, d, sock); d.count() != 1 {
		t.Error("locked out although the mode is headless")
	}

	// The socket is only known from settings that could not be read: the note is found in the directory
	h.after.mode = lockAny
	h.keepNote(time.Time{})
	d.lock.set(scene.Unlocked)
	if lockInstead(log, d, filepath.Join(t.TempDir(), "s"), sock+"-default"); d.count() != 2 {
		t.Errorf("%d locks with another name for the socket", d.count())
	}
	// systemd does not start it again: it tries more than once itself, and then leaves the note
	h.keepNote(time.Time{})
	bad := &fakeDesk{seated: true, idle: time.Hour, ignored: true, lock: &fakeLock{l: scene.Unlocked}}
	if lockInstead(log, bad, sock); bad.count() != lockTries {
		t.Errorf("%d tries", bad.count())
	}
	if _, _, ok := readNote(lockNote(sock)); !ok {
		t.Error("not locked, and the note is gone")
	}
}

// Stopped on the host at the same moment as by the last device, or as the gateway went away: locked all the same
func TestLockAfterUseStoppedTwice(t *testing.T) {
	for _, end := range []func(*serveEnv){
		func(e *serveEnv) { e.send(ipc.CtrlCaptureStop) },
		func(e *serveEnv) { e.gw.Close() },
	} {
		e := newLockEnv(t, lockHeadless, &fakeDesk{})
		e.start()
		s := e.opener.last()
		s.mu.Lock()
		s.doneAtClose = true
		s.mu.Unlock()
		end(e)
		e.logged("locked the desktop after use")
	}
}

// The log says when the setting does nothing
func TestLockAfterUseSaysSo(t *testing.T) {
	e := newLockEnv(t, lockHeadless, &fakeDesk{seated: true})
	e.gw.Close()
	<-e.done
	e.connect()
	e.logged("will not be locked after use")
}

// The gateway went away, and with it the devices; and the helper itself ends before the time is up
func TestLockAfterUseWithoutGateway(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	e.start()
	e.gw.Close()
	<-e.done
	e.logged("locked the desktop after use")

	d = &fakeDesk{}
	e = newLockEnv(t, lockHeadless, d)
	lockDelay = time.Hour
	e.start()
	e.gw.Close()
	<-e.done
	if e.h.lockAtExit(); d.count() != 1 {
		t.Error("not locked at the end")
	}
	if e.h.lockAtExit(); d.count() != 1 {
		t.Error("locked twice")
	}
}

// The page is told only when it matters
func TestLocksOut(t *testing.T) {
	for _, c := range []struct {
		mode string
		desk *fakeDesk
		want bool
	}{
		{lockAny, &fakeDesk{seated: true}, true},
		{lockAny, &fakeDesk{seatErr: errors.New("no logind")}, true},
		{lockAny, &fakeDesk{}, false},
		{lockHeadless, &fakeDesk{seated: true}, false},
		{lockOff, &fakeDesk{seated: true}, false},
	} {
		e := newLockEnv(t, c.mode, c.desk)
		e.gw.Close()
		<-e.done
		e.connect()
		if got := e.gw.Remote().Has(ipc.CapLocksOut); got != c.want {
			t.Errorf("%s, seated=%v err=%v: %v", c.mode, c.desk.seated, c.desk.seatErr, got)
		}
	}
}
