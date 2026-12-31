package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// Values of -lock-after-use: whether the desktop is locked when the last device has left. Off by default.
//
// Only a headless session is locked: it can be unlocked from a device. The desktop in front of the machine cannot,
// because GNOME does not share it while it is locked. "headless" does nothing when it is not certain that the session has
// no seat.
const (
	lockOff      = "off"
	lockHeadless = "headless"
	lockAny      = "any" // was tried for the desktop in front of the machine, and is refused
)

// desk is what locking needs from the host (scene.Desk).
type desk interface {
	Lock(ctx context.Context) error
	Locked(ctx context.Context) (bool, error)
	Seated(ctx context.Context) (bool, error)
}

// afterUse locks the desktop lockDelay after the last device left. A device that comes back in that time (the page was
// loaded again, the phone changed networks) finds it as it was.
type afterUse struct {
	mode string
	desk desk
	note string // a file that is there from the start of sharing until the lock, for a helper that ends in between ("": none)
	sock string // the socket of this helper, which the note names

	mu    sync.Mutex
	timer *time.Timer // running while a lock is due
	inUse bool        // a device uses the desktop, or came back before the lock that was due: no timer, but not locked either
	ended bool        // lockAtExit was called: what still comes from a cleanup that was stuck does not count any more
	busy  sync.WaitGroup
	// failed is set while the last try to lock did not lock the desktop
	failed bool
}

// Variables for the tests.
var (
	lockDelay  = time.Minute
	lockRetry  = 10 * time.Second
	lockSettle = 3 * time.Second // GNOME says that the screen is locked when the lock screen has slid in
)

const lockTries = 5

func (a *afterUse) on() bool { return a.mode == lockHeadless }

// lockOwed is called when the helper starts: one before it may have ended without the lock that was due. That one may have
// been an older version, or have had another name for the socket: then it left its note under another name.
func (h *helper) lockOwed() {
	a := &h.after
	if a.note == "" {
		return
	}
	left, _, ok := readNote(a.note)
	var others []string
	for _, n := range noteFiles(filepath.Dir(a.note), a.sock) {
		if n == a.note {
			continue
		}
		at, sock, is := readNote(n)
		if !is {
			continue
		}
		if !sameSocket(sock, a.sock) {
			if a.on() { // that helper may be about to start: it gets the time to
				time.AfterFunc(lockDelay, func() { h.takeOver(n) })
			}
			continue
		}
		if !ok || at.After(left) {
			left = at
		}
		ok = true
		others = append(others, n)
	}
	if !ok {
		return
	}
	if !a.on() {
		h.dropNote()
	}
	if !a.on() || h.keepNote(left) { // the others go only when this one is there
		for _, n := range others {
			if err := os.Remove(n); err != nil {
				h.log.Warn("cannot remove the note that the desktop has to be locked", "err", err)
			}
		}
	}
	if !a.on() {
		return
	}
	h.log.Info("the desktop was not locked after the last use; it will be, unless a device connects")
	h.leftAt(left)
}

// takeOver does the lock that a helper with another socket left to the next one (the setting was changed, perhaps), unless
// that one runs. It becomes the lock of this helper, which does not lock while a device uses the desktop.
func (h *helper) takeOver(note string) {
	left, sock, ok := readNote(note)
	if !ok || answers(sock) {
		return
	}
	a := &h.after
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer == nil && !a.inUse && !a.ended {
		h.log.Info("a helper with another socket did not lock the desktop after the last use; locking it")
		h.leftAtLocked(left)
	}
	if _, _, ok := readNote(h.after.note); ok { // this one's own is there: nothing gets lost
		if err := os.Remove(note); err != nil {
			h.log.Warn("cannot remove the note that the desktop has to be locked", "err", err)
		}
	}
}

// lockInstead is for a helper that cannot start: no device will come back, so a lock that is due is not put off. It is
// not certain which socket this helper was to have, as the configuration may be what is wrong: every note in dir, where
// they all are, counts whose helper is not running. Older versions had them next to the socket: socks are those it may be.
func lockInstead(log *slog.Logger, d desk, dir string, socks ...string) {
	for _, n := range noteFiles(dir, socks...) {
		lockFor(log, d, n)
	}
}

// noteFiles returns what may be notes: those in dir, and those next to socks.
func noteFiles(dir string, socks ...string) (notes []string) {
	dirs := []string{dir}
	for _, s := range socks {
		dirs = append(dirs, filepath.Dir(s))
	}
	seen := map[string]bool{}
	for _, dir := range dirs {
		if seen[dir] {
			continue
		}
		seen[dir] = true
		files, _ := os.ReadDir(dir) // no directory: no note
		for _, f := range files {
			if strings.HasSuffix(f.Name(), lockNoteSuffix) {
				notes = append(notes, filepath.Join(dir, f.Name()))
			}
		}
	}
	return notes
}

// sameSocket reports whether a and b are one socket, also through a link (/var/run is one to /run).
func sameSocket(a, b string) bool {
	if a == b {
		return true
	}
	fa, erra := os.Stat(a)
	fb, errb := os.Stat(b)
	return erra == nil && errb == nil && os.SameFile(fa, fb)
}

// answers reports whether a helper is running on sock.
func answers(sock string) bool {
	c, err := net.DialTimeout("unix", sock, 500*time.Millisecond)
	if err == nil {
		c.Close()
	}
	return err == nil
}

// lockFor does the lock that a helper left to the next one with note, unless that one is running.
func lockFor(log *slog.Logger, d desk, note string) {
	for try := 1; ; try++ {
		_, sock, ok := readNote(note)
		if !ok || answers(sock) {
			return
		}
		h := &helper{log: log, after: afterUse{mode: lockHeadless, desk: d, sock: sock, note: note}}
		if !h.lockNow() {
			h.dropNote()
			return
		}
		if try == lockTries {
			return // the note stays
		}
		time.Sleep(lockRetry)
	}
}

const lockNoteSuffix = ".lock-due"

// lockNote is the note, in dir, of the helper that listens on sock: one on another socket has its own, or a second
// helper that cannot start would lock under the first.
func lockNote(dir, sock string) string {
	sock = absPath(sock)
	name := filepath.Base(sock)
	if filepath.Dir(sock) != absPath(dir) {
		name = fmt.Sprintf("%x", sha256.Sum256([]byte(sock)))[:16]
	}
	return filepath.Join(dir, name+lockNoteSuffix)
}

// absPath returns p as an absolute path (p itself if there is no telling).
func absPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// readNote reads what keepNote wrote. The time is now if a device was connected until the end. What somebody else put
// there, in a directory that others can write to, is no note.
func readNote(path string) (left time.Time, sock string, ok bool) {
	if fi, err := os.Lstat(path); err != nil || !fi.Mode().IsRegular() { // opening a pipe would wait
		return time.Time{}, "", false
	}
	b, err := safefile.ReadFile(path)
	if err != nil {
		return time.Time{}, "", false
	}
	at, sock, _ := strings.Cut(string(b), "\n")
	if sock == "" { // of an older version, next to its socket
		sock = strings.TrimSuffix(path, lockNoteSuffix)
	}
	now := time.Now()
	left, err = time.Parse(time.RFC3339Nano, at)
	if err != nil || left.After(now) {
		left = now
	}
	return left, sock, true
}

// keepNote writes the note: when the last device left (zero: one is connected). It reports whether the note is there.
func (h *helper) keepNote(left time.Time) bool {
	a := &h.after
	if a.note == "" {
		return false
	}
	s := ""
	if !left.IsZero() {
		s = left.Format(time.RFC3339Nano)
	}
	if a.sock != "" {
		s += "\n" + a.sock
	}
	if err := safefile.WriteFileAtomic(a.note, []byte(s)); err != nil {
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
func (h *helper) deviceLeft() { h.leftAt(time.Now()) }

func (h *helper) leftAt(left time.Time) {
	a := &h.after
	if !a.on() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	h.leftAtLocked(left)
}

// leftAtLocked is leftAt with a.mu held.
func (h *helper) leftAtLocked(left time.Time) {
	a := &h.after
	if a.ended {
		return
	}
	if a.timer != nil {
		a.timer.Stop()
	}
	a.inUse = false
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
		a.busy.Add(1)
		a.mu.Unlock()
		defer a.busy.Done()
		again := h.lockNow()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.timer != t {
			return
		}
		a.timer = nil
		a.failed = again
		if !again {
			h.dropNote()
		} else if try < lockTries {
			a.due(h, lockRetry, try+1)
		} // else the note stays: the next helper tries again
	})
	a.timer = t
}

// lockAtExit locks at once if a lock is due, or if a device still uses the desktop: then serve did not finish in the time
// that main gives it.
func (h *helper) lockAtExit() {
	a := &h.after
	a.mu.Lock()
	due := a.timer != nil || a.inUse
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
	}
	a.inUse = false
	a.ended = true
	a.mu.Unlock()
	a.busy.Wait()
	if due && !h.lockNow() {
		h.dropNote()
	}
}

// lockNow locks the desktop if it is a headless session, and reports whether to try again.
func (h *helper) lockNow() (again bool) {
	a := &h.after
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seated, err := a.desk.Seated(ctx)
	if err != nil {
		h.log.Warn("cannot tell whether this is a headless session", "err", err)
		return true
	}
	if seated {
		h.log.Warn("not locking: only a headless session can be unlocked from a device", "lock_after_use", a.mode)
		return false
	}
	// If this cannot be told, lock: that does nothing to a desktop that is locked. The scene does not tell it: it is
	// "locked" for a screen that is only dark, too
	if locked, lerr := a.desk.Locked(ctx); lerr == nil && locked {
		h.log.Info("already locked after use")
		return false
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

// sayNoLock says in the log when the setting does nothing for this desktop.
func (h *helper) sayNoLock(ctx context.Context) {
	if !h.after.on() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if seated, err := h.after.desk.Seated(ctx); seated {
		h.log.Warn("the desktop will not be locked after use: it is the one in front of the machine, not a headless session", "lock_after_use", h.after.mode)
	} else if errors.Is(err, scene.ErrWhichDesktop) {
		h.log.Warn("the desktop will not be locked after use as long as this is so", "why", err, "lock_after_use", h.after.mode)
	}
}

// tellNoLock tells the device that has just connected if it cannot count on the lock, so that its user can lock the
// desktop.
func (h *helper) tellNoLock(ctx context.Context, c *ipc.Conn) {
	a := &h.after
	if !a.on() || !c.Remote().Has(ipc.CapNoLock) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	a.mu.Lock()
	failed := a.failed
	a.mu.Unlock()
	seated, err := a.desk.Seated(ctx)
	reason := ""
	switch {
	case ctx.Err() == context.Canceled:
		return
	case err != nil:
		reason = ipc.NoLockUnclear
	case seated:
		reason = ipc.NoLockSeated
	case failed:
		reason = ipc.NoLockFailed
	default:
		return
	}
	if err := c.Send(&ipc.Control{Kind: ipc.CtrlNoLock, Reason: reason}); err != nil {
		h.log.Debug("cannot send no_lock", "err", err)
	}
}
