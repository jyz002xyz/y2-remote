package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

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
	fail    int  // Lock fails this many times
	ignored bool // GNOME says yes and does nothing
	locks   int  // calls of Lock
}

func (d *fakeDesk) Lock(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.locks++
	if d.locks <= d.fail {
		return errors.New("no answer")
	}
	if !d.ignored {
		d.lock.set(scene.Locked)
	}
	return nil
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
	delay, retry, settle := lockDelay, lockRetry, lockSettle
	lockDelay, lockRetry, lockSettle = 150*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { lockDelay, lockRetry, lockSettle = delay, retry, settle }) // after the connection has ended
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
		{"not certain: as in front of the machine", lockHeadless, &fakeDesk{seatErr: errors.New("no logind"), idle: long}, 0, "only a headless session"},
		{"no answer at first", lockHeadless, &fakeDesk{fail: 2}, 3, "locked the desktop after use"},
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

// Stopped on the host: someone is there
func TestLockAfterUseStoppedOnHost(t *testing.T) {
	d := &fakeDesk{seated: true, idle: time.Hour}
	e := newLockEnv(t, lockAny, d)
	e.start()
	e.closeOutside()
	time.Sleep(2 * lockDelay)
	if d.count() != 0 {
		t.Error("locked")
	}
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
