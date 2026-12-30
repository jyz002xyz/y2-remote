package main

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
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
	Restarting(ctx context.Context) (bool, error)
	Later(ctx context.Context, args ...string) error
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
	inUse bool        // a device uses the desktop, or came back before the lock that was due: no timer, but not locked either
	ended bool        // lockAtExit was called: what still comes from a cleanup that was stuck does not count any more
	busy  sync.WaitGroup
}

// Variables for the tests.
var (
	lockDelay  = time.Minute
	lockRetry  = 10 * time.Second
	lockSettle = 3 * time.Second // GNOME says that the screen is locked when the lock screen has slid in
	lockGrace  = 15 * time.Second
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
	_, left, ok := readNote(a.note)
	if !ok {
		return
	}
	if !a.on() {
		h.dropNote()
		return
	}
	h.log.Info("the desktop was not locked after the last use; it will be, unless a device connects")
	h.leftAt(left)
}

// lockInstead is for a helper that cannot start: no device will come back, so a lock that is due is not put off. The
// mode is that of the helper that left the note, as the configuration may be what is wrong. For the same reason it is not
// certain which socket this helper was to have: every note next to one of socks counts whose helper is not running.
func lockInstead(log *slog.Logger, d desk, socks ...string) {
	seen := map[string]bool{}
	for _, s := range socks {
		dir := filepath.Dir(s)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		files, _ := os.ReadDir(dir) // no directory: no note
		for _, f := range files {
			if sock, ok := strings.CutSuffix(f.Name(), lockNoteSuffix); ok {
				lockFor(log, d, filepath.Join(dir, sock))
			}
		}
	}
}

// lockFor does the lock that the helper on sock left to the next one, unless that one is running.
func lockFor(log *slog.Logger, d desk, sock string) {
	for try := 1; ; try++ {
		mode, left, ok := readNote(lockNote(sock))
		if !ok {
			return
		}
		if c, err := net.DialTimeout("unix", sock, 500*time.Millisecond); err == nil {
			c.Close()
			return
		}
		h := &helper{log: log, after: afterUse{mode: mode, desk: d, note: lockNote(sock)}}
		if !h.lockNow(left) {
			h.dropNote()
			return
		}
		if try == lockTries {
			return // the note stays
		}
		time.Sleep(lockRetry)
	}
}

// lockWatchArg, with the socket after it, makes this program run lockWatch instead of the helper. After an update the
// helper that still runs starts the new program with it: what it means has to stay the same.
const lockWatchArg = "-lock-watch"

// lockWatch runs beside a helper that is being restarted (lockAtExit). The next one may never get to run (systemd cannot
// start it, or does not try any more): lockGrace after the lock was due, it is done from here. A next helper that did
// run has removed the note or written another time into it, or is still at it. ready tells the helper that it can leave
// the lock to this one; until then it does not.
func lockWatch(log *slog.Logger, d desk, sock string, ready func() error) {
	// The text of the note is compared, not the time that readNote makes of it: that is another one each time if the clock
	// was set back
	was, err := os.ReadFile(lockNote(sock))
	_, left, ok := readNote(lockNote(sock))
	if err != nil || !ok {
		return
	}
	if err := ready(); err != nil {
		log.Warn("cannot tell systemd that this program is ready", "err", err)
	}
	time.Sleep(time.Until(left.Add(lockDelay + lockGrace)))
	if now, err := os.ReadFile(lockNote(sock)); err == nil && bytes.Equal(now, was) {
		lockFor(log, d, sock)
	} else {
		log.Info("not locking: a helper has run since")
	}
}

const lockNoteSuffix = ".lock-due"

// lockNote is the note of the helper that listens on sock: one on another socket has its own, or a second helper that
// cannot start would lock under the first.
func lockNote(sock string) string { return sock + lockNoteSuffix }

// readNote reads what keepNote wrote. The time is now if a device was connected until the end.
func readNote(path string) (mode string, left time.Time, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", time.Time{}, false
	}
	mode, at, _ := strings.Cut(string(b), " ")
	now := time.Now()
	left, err = time.Parse(time.RFC3339Nano, at)
	if err != nil || left.After(now) {
		left = now
	}
	return mode, left, true
}

// keepNote writes the note: the mode, and when the last device left (zero: one is connected).
func (h *helper) keepNote(left time.Time) bool {
	a := &h.after
	if a.note == "" {
		return false
	}
	s := a.mode + " "
	if !left.IsZero() {
		s += left.Format(time.RFC3339Nano)
	}
	if err := os.WriteFile(a.note, []byte(s), 0o600); err != nil {
		h.log.Warn("cannot keep the note that the desktop has to be locked", "err", err)
		return false
	}
	return true
}

func (h *helper) dropNote() {
	if h.after.note == "" {
		return
	}
	if err := os.Remove(h.after.note); err != nil && !os.IsNotExist(err) {
		h.log.Warn("cannot remove the note that the desktop has to be locked", "err", err)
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
	a.inUse = true
	return true
}

// deviceUses is called when screen sharing has started.
func (h *helper) deviceUses() {
	a := &h.after
	if !a.on() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended {
		return
	}
	a.inUse = true
	h.keepNote(time.Time{})
}

// deviceLeft is called when screen sharing ended: no device is left, the gateway is gone, or it was stopped on the host.
// (The last one does not mean that someone is there: a monitor that goes away stops it too, and a headless session has
// nobody. Someone who does use the computer is spared by lockNow.)
func (h *helper) deviceLeft() { h.leftAt(time.Now()) }

func (h *helper) leftAt(left time.Time) {
	a := &h.after
	if !a.on() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ended {
		return
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.inUse = false
	a.left = left
	h.keepNote(left) // a helper that takes over goes on with this minute instead of starting a new one
	a.due(h, max(0, lockDelay-time.Since(left)), 1)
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
		again := h.lockNow(left)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.timer != t {
			return
		}
		a.timer = nil
		if !again {
			h.dropNote()
		} else if try < lockTries {
			a.due(h, lockRetry, try+1)
		} // else the note stays: the next helper tries again
	})
	a.timer = t
}

// lockAtExit locks at once if a lock is due, or if a device still uses the desktop: then serve did not finish in the time
// that main gives it. Only the desktop in front of the machine is left alone if the helper is being restarted, maybe from
// the very device that was connected, which would be locked out: the note stays, and the next helper locks when the minute
// is over, unless the device comes back. It does not matter whether the device seems to have left before: the gateway may
// be restarted together with the helper, and end first. Without a next helper or a note nobody would lock, and without
// lockWatch nobody would if the next helper does not get to run: then it is locked now.
func (h *helper) lockAtExit() {
	a := &h.after
	a.mu.Lock()
	due, left := a.timer != nil, a.left
	if due {
		a.timer.Stop()
		a.timer = nil
	}
	if a.inUse {
		due, left = true, time.Now()
		a.inUse = false
	}
	a.ended = true
	a.mu.Unlock()
	a.busy.Wait()
	if !due {
		return
	}
	if a.mode == lockAny {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		seated, err := a.desk.Seated(ctx)
		restarting, rerr := a.desk.Restarting(ctx)
		wait := (seated || err != nil) && rerr == nil && restarting && h.keepNote(left)
		if wait {
			if err := a.desk.Later(ctx, lockWatchArg, strings.TrimSuffix(a.note, lockNoteSuffix)); err != nil {
				h.log.Warn("locking now, although the helper is being restarted: nothing would do it if it did not run again", "err", err)
				wait = false
			}
		}
		cancel()
		if wait {
			h.log.Info("not locking yet, as the helper is being restarted: it does it when it runs again, unless a device connects")
			return
		}
	}
	if !h.lockNow(left) {
		h.dropNote()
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
		if a.mode != lockAny {
			return true
		}
	}
	if a.mode != lockAny && seated {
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
	ctx, done := context.WithTimeout(context.Background(), lockSettle+time.Second) // what was asked before may have taken long
	defer done()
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
