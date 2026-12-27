package main

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
)

// Values of -lock-after-use: whether the desktop is locked when the last device has left. Off by default.
//
// A headless session can be unlocked from a device. The desktop in front of the machine cannot, because GNOME does not
// share it while it is locked: after that, someone has to be there. So that one has a value of its own, and "headless"
// does nothing when it is not certain that the session has no seat.
const (
	lockOff      = "off"
	lockHeadless = "headless"
	lockAny      = "any"
)

// desk is what locking needs from the host (scene.Desk).
type desk interface {
	Lock(ctx context.Context) error
	Locked(ctx context.Context) (bool, error)
	Idle(ctx context.Context) (time.Duration, error)
	Seated(ctx context.Context) (bool, error)
}

// afterUse locks the desktop lockDelay after the last device left. A device that comes back in that time (the page was
// loaded again, the phone changed networks) finds it as it was.
type afterUse struct {
	mode string
	desk desk
	note string // a file that is there from the start of sharing until the lock, for a helper that ends in between ("": none)

	mu    sync.Mutex
	timer *time.Timer // running while a lock is due
	left  time.Time   // when the last device left
	cut   bool        // the helper ended while a device was connected
	busy  sync.WaitGroup
}

// Variables for the tests.
var (
	lockDelay  = time.Minute
	lockRetry  = 10 * time.Second
	lockSettle = 3 * time.Second // GNOME says that the screen is locked when the lock screen has slid in
)

const lockTries = 5

// idleSlack: releasing what a device held down, when it leaves, counts as input too.
const idleSlack = 5 * time.Second

func (a *afterUse) on() bool { return a.mode == lockHeadless || a.mode == lockAny }

// lockOwed is called when the helper starts: one before it may have ended without the lock that was due.
func (h *helper) lockOwed() {
	a := &h.after
	if a.note == "" {
		return
	}
	if _, err := os.Lstat(a.note); err != nil {
		return
	}
	if !a.on() {
		h.keepNote(false)
		return
	}
	h.log.Info("the desktop was not locked after the last use; it will be, unless a device connects")
	h.deviceLeft()
}

// keepNote writes or removes the note.
func (h *helper) keepNote(keep bool) {
	a := &h.after
	if a.note == "" {
		return
	}
	var err error
	if keep {
		err = os.WriteFile(a.note, nil, 0o600)
	} else if err = os.Remove(a.note); os.IsNotExist(err) {
		err = nil
	}
	if err != nil {
		h.log.Warn("cannot keep the note that the desktop has to be locked", "err", err)
	}
}

// deviceCame is called when screen sharing is about to start. It reports whether a lock was due: if sharing does not
// start, deviceLeft has to be called again.
func (h *helper) deviceCame() (due bool) {
	a := &h.after
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer == nil {
		return false
	}
	a.timer.Stop()
	a.timer = nil
	return true
}

// deviceLeft is called when screen sharing ended: no device is left, the gateway is gone, or it was stopped on the host.
// (The last one does not mean that someone is there: a monitor that goes away stops it too, and a headless session has
// nobody. Someone who does use the computer is spared by lockNow.)
func (h *helper) deviceLeft() {
	a := &h.after
	if !a.on() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		a.timer.Stop()
	}
	a.left = time.Now()
	a.due(h, lockDelay, 1)
}

// due starts the timer. Called with a.mu held.
func (a *afterUse) due(h *helper, d time.Duration, try int) {
	var t *time.Timer
	t = time.AfterFunc(d, func() {
		a.mu.Lock()
		if a.timer != t { // a device came back meanwhile
			a.mu.Unlock()
			return
		}
		left := a.left
		a.busy.Add(1)
		a.mu.Unlock()
		defer a.busy.Done()
		again := h.lockNow(left) && try < lockTries
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.timer != t {
			return
		}
		a.timer = nil
		if again {
			a.due(h, lockRetry, try+1)
			return
		}
		h.keepNote(false)
	})
	a.timer = t
}

// lockAtExit locks at once if a lock is due. Only the desktop in front of the machine is left alone if a device was
// connected until now: often the helper is just being restarted, from that very device, which would be locked out. The
// note stays, and the next helper locks unless the device comes back.
func (h *helper) lockAtExit() {
	a := &h.after
	a.mu.Lock()
	due, left, cut := a.timer != nil, a.left, a.cut
	if due {
		a.timer.Stop()
		a.timer = nil
	}
	a.mu.Unlock()
	a.busy.Wait()
	if !due {
		return
	}
	if cut && a.note != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		seated, err := a.desk.Seated(ctx)
		cancel()
		if seated || err != nil {
			h.log.Info("not locking yet, as a device was connected: the helper does it when it runs again, unless a device connects")
			return
		}
	}
	if !h.lockNow(left) {
		h.keepNote(false)
	}
}

// lockNow locks the desktop if that is (still) wanted, and reports whether to try again.
func (h *helper) lockNow(left time.Time) (again bool) {
	a := &h.after
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seated, err := a.desk.Seated(ctx)
	if err != nil {
		h.log.Warn("cannot tell whether this is a headless session", "err", err)
	}
	if a.mode == lockHeadless && (seated || err != nil) {
		h.log.Warn("not locking: only a headless session can be unlocked from a device", "lock_after_use", a.mode)
		return false
	}
	// If this cannot be told, lock: that does nothing to a desktop that is locked. The scene does not tell it: it is
	// "locked" for a screen that is only dark, too
	if locked, lerr := a.desk.Locked(ctx); lerr == nil && locked {
		h.log.Info("already locked after use")
		return false
	}
	if seated || err != nil {
		// Someone may be at the machine
		if idle, ierr := a.desk.Idle(ctx); ierr == nil && idle < time.Since(left)-idleSlack {
			h.log.Info("not locking: the computer is being used")
			return false
		}
	}
	if err := a.desk.Lock(ctx); err != nil {
		h.log.Error("cannot lock the desktop after use", "err", err)
		return true
	}
	src := h.lockSource()
	defer src.Close()
	for end := time.Now().Add(lockSettle); time.Now().Before(end); time.Sleep(lockSettle / 20) {
		locked, lerr := a.desk.Locked(ctx)
		if lerr != nil {
			locked = src.Read(ctx) == scene.Locked
		}
		if locked {
			h.log.Info("locked the desktop after use", "lock_after_use", a.mode)
			return false
		}
	}
	h.log.Error("GNOME did not lock the desktop (is locking switched off in its settings?)")
	return true
}

// locksOut reports whether a device will find the desktop locked, with no way to unlock it from there (hello capability
// locks_out: the page then warns). It also says in the log when the setting does nothing for this desktop.
func (h *helper) locksOut(ctx context.Context) bool {
	if !h.after.on() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	seated, err := h.after.desk.Seated(ctx)
	if h.after.mode == lockAny {
		return seated || err != nil
	}
	if seated {
		h.log.Warn("the desktop will not be locked after use: it is the one in front of the machine, not a headless session", "lock_after_use", h.after.mode)
	}
	return false
}
