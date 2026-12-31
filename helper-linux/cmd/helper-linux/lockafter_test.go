package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
	seated  bool
	seatErr error
	fail    int // Lock fails this many times
	hintErr error
	dark    bool // the screen is dark but not locked, until Lock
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
	for _, c := range []struct {
		name  string
		desk  *fakeDesk
		locks int
		log   string
	}{
		{"headless", &fakeDesk{}, 1, "locked the desktop after use"},
		{"does not lock out", &fakeDesk{seated: true}, 0, "only a headless session"},
		{"not certain: as in front of the machine", &fakeDesk{seatErr: errors.New("no logind")}, 0, "cannot tell whether this is a headless session"},
		{"no answer at first", &fakeDesk{fail: 2}, 3, "locked the desktop after use"},
		{"logind does not say", &fakeDesk{hintErr: errors.New("no logind")}, 1, "locked the desktop after use"},
		{"locking is switched off", &fakeDesk{ignored: true}, lockTries, "GNOME did not lock"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := c.desk
			e := newLockEnv(t, lockHeadless, d)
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

// Stopped on the host, by a button or because a monitor went away: locked too
func TestLockAfterUseStoppedOnHost(t *testing.T) {
	e := newLockEnv(t, lockHeadless, &fakeDesk{})
	e.start()
	e.closeOutside()
	e.logged("locked the desktop after use")

	// The device came back in time, but sharing was stopped while it started
	e = newLockEnv(t, lockHeadless, &fakeDesk{})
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
	if e.h.lockNow(); d.count() != 1 {
		t.Error("a dark screen was taken for a locked one")
	}
	if e.h.lockNow(); d.count() != 1 {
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
}

// The helper ends with a device connected, or in the minute after it left: locked at once, whether the gateway ended
// first or not. The desktop in front of the machine is left alone
func TestLockAfterUseAtExit(t *testing.T) {
	for name, leave := range map[string]func(*serveEnv){
		"connected":     func(*serveEnv) {},
		"told":          func(e *serveEnv) { e.send(ipc.CtrlCaptureStop); e.logged("screen sharing session ended") },
		"gateway ended": func(e *serveEnv) { e.gw.Close(); <-e.done },
	} {
		for _, seated := range []bool{false, true} {
			d := &fakeDesk{seated: seated}
			e := newLockEnv(t, lockHeadless, d)
			lockDelay = time.Hour
			e.h.after.note = filepath.Join(t.TempDir(), "lock-due")
			ctx, stop := context.WithCancel(context.Background())
			e.ctx = ctx
			e.gw.Close()
			<-e.done
			e.connect()
			e.start()
			e.waitFor(ipc.CtrlScrollPref) // sent after the start has been noted
			leave(e)
			stop()
			<-e.done
			e.h.lockAtExit()
			_, _, note := readNote(e.h.after.note)
			if want := map[bool]int{false: 1, true: 0}[seated]; d.count() != want || note {
				t.Errorf("%s, seated %v: %d locks, note %v", name, seated, d.count(), note)
			}
		}
	}
}

// After the lock, the end of the helper changes nothing: the desktop may have been unlocked from a device
func TestLockAfterUseThenEnds(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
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
	if _, _, note := readNote(e.h.after.note); d.count() != 1 || note {
		t.Errorf("%d locks, note %v", d.count(), note)
	}
}

// What is stuck when the helper ends does not keep the desktop open: main waits only so long, and then the desktop is
// locked although it is not known yet that no device is left
func TestLockAfterUseStuck(t *testing.T) {
	const closing, opening = "closing the session", "opening one for a device that came back"
	for _, what := range []string{closing, opening} {
		d := &fakeDesk{}
		e := newLockEnv(t, lockHeadless, d)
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
		if what == closing {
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
			t.Fatalf("%s: not stuck", what)
		case <-time.After(20 * time.Millisecond):
		}
		check := func(when string) {
			t.Helper()
			if _, _, note := readNote(e.h.after.note); d.count() != 1 || note {
				t.Errorf("%s, %s: %d locks, note %v", what, when, d.count(), note)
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
	before := time.Now().Round(0)
	e.h.deviceLeft()
	if left, _, ok := readNote(e.h.after.note); !ok || left.Before(before) || left.After(time.Now()) {
		t.Errorf("read back: %v %v, want from %v", left, ok, before)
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
	if left, _, _ := readNote(e.h.after.note); left.After(time.Now()) {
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

// Only a file that the helper itself can have written is a note
func TestLockNoteOnlyOwnFile(t *testing.T) {
	dir := t.TempDir()
	real, link, pipe := filepath.Join(dir, "real"), filepath.Join(dir, "link"), filepath.Join(dir, "pipe")
	if err := errors.Join(os.WriteFile(real, nil, 0o600), os.Symlink(real, link), syscall.Mkfifo(pipe, 0o600)); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{real: true, link: false, pipe: false, dir: false} {
		if _, _, ok := readNote(path); ok != want {
			t.Errorf("%s: %v", filepath.Base(path), ok)
		}
	}
	if os.Getuid() != 0 { // a file of root
		if _, _, ok := readNote("/etc/hostname"); ok {
			t.Error("took a file of somebody else for a note")
		}
	}
}

// A helper that cannot start does what the one before it left to it, unless that one is still there
// While a device uses the desktop through this helper, the lock that another one left waits for the end of that
func TestTakeOverInUse(t *testing.T) {
	d := &fakeDesk{}
	e := newLockEnv(t, lockHeadless, d)
	dir, other := t.TempDir(), filepath.Join(t.TempDir(), "s")
	e.h.after.note, e.h.after.sock = lockNote(dir, "own"), "own"
	note := lockNote(dir, other)
	(&helper{log: e.h.log, after: afterUse{mode: lockHeadless, sock: other, note: note}}).keepNote(time.Now().Add(-time.Hour))
	e.h.deviceUses()
	e.h.takeOver(note)
	time.Sleep(2 * lockDelay)
	if _, _, ok := readNote(note); ok || d.count() != 0 {
		t.Fatalf("note there %v, %d locks", ok, d.count())
	}
	e.h.deviceLeft()
	e.logged("locked the desktop after use")
}

// A helper takes over the note of an older version, which is next to its socket, and after some time that of a helper
// that had another socket, but not that of one that is running (again)
func TestLockOwedTakesOver(t *testing.T) {
	for _, mode := range []string{lockHeadless, lockOff} {
		newLockEnv(t, mode, &fakeDesk{}) // short times
		dir, sock := t.TempDir(), filepath.Join(t.TempDir(), "s")
		old, moved, running := sock+lockNoteSuffix, filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
		left := time.Now().Add(-time.Second)
		if err := os.WriteFile(old, []byte(left.Add(-time.Hour).Format(time.RFC3339Nano)), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := ipc.Listen(running)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		log := slog.New(slog.DiscardHandler)
		back := filepath.Join(t.TempDir(), "c") // starts again soon
		for _, s := range []string{moved, running, back} {
			(&helper{log: log, after: afterUse{mode: lockHeadless, sock: s, note: lockNote(dir, s)}}).keepNote(left)
		}
		d := &fakeDesk{lock: &fakeLock{l: scene.Unlocked}}
		h := &helper{log: log, after: afterUse{mode: mode, desk: d, sock: sock, note: lockNote(dir, sock)}}
		// The same socket under another name, on which this helper listens already
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(filepath.Dir(sock), link); err != nil {
			t.Fatal(err)
		}
		linked := filepath.Join(link, "s")
		(&helper{log: log, after: afterUse{mode: lockHeadless, sock: linked, note: lockNote(dir, linked)}}).keepNote(left)
		own, err := ipc.Listen(sock)
		if err != nil {
			t.Fatal(err)
		}
		defer own.Close()
		lockDelay = time.Second
		h.lockOwed()
		there := func(s string) bool { _, _, ok := readNote(lockNote(dir, s)); return ok }
		if _, err := os.Lstat(old); !os.IsNotExist(err) || there(linked) {
			t.Errorf("%s: a note for its own socket is still there", mode)
		}
		if !there(moved) || !there(back) {
			t.Errorf("%s: took the note of a helper that may be about to start", mode)
		}
		b, err := ipc.Listen(back)
		if err != nil {
			t.Fatal(err)
		}
		defer b.Close()
		// Without the lock, the notes of others are left alone
		for end := time.Now().Add(5 * time.Second); mode == lockHeadless && there(moved) && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if mode == lockOff {
			time.Sleep(lockDelay + 200*time.Millisecond)
		}
		if there(moved) != (mode == lockOff) || !there(running) || !there(back) {
			t.Errorf("%s: notes: moved %v, running %v, back %v", mode, there(moved), there(running), there(back))
		}
		want := 0
		if mode == lockHeadless {
			want = 1
		}
		for end := time.Now().Add(5 * time.Second); d.count() < want && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if h.lockAtExit(); d.count() != want {
			t.Errorf("%s: %d locks, want %d", mode, d.count(), want)
		}
		if _, _, ok := readNote(h.after.note); ok {
			t.Errorf("%s: a note is left", mode)
		}
	}
}

func TestLockInstead(t *testing.T) {
	newLockEnv(t, lockOff, &fakeDesk{}) // short times
	dir := t.TempDir()
	sock := filepath.Join(dir, "s")
	log := slog.New(slog.DiscardHandler)
	d := &fakeDesk{lock: &fakeLock{l: scene.Unlocked}}
	h := &helper{log: log, after: afterUse{mode: lockHeadless, note: lockNote(dir, sock)}}
	if lockInstead(log, d, dir, sock); d.count() != 0 {
		t.Error("locked without a note")
	}
	h.keepNote(time.Time{})
	l, err := ipc.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	if lockInstead(log, d, dir, sock); d.count() != 0 {
		t.Error("locked under a helper that is running")
	}
	if lockInstead(log, d, dir, sock+"2"); d.count() != 0 {
		t.Error("a helper on another socket in the same directory locked for this one")
	}
	l.Close()
	if lockInstead(log, d, dir, sock); d.count() != 1 {
		t.Errorf("%d locks", d.count())
	}
	if _, _, ok := readNote(lockNote(dir, sock)); ok {
		t.Error("the note is still there")
	}
	h.keepNote(time.Time{})
	seated := &fakeDesk{seated: true, lock: &fakeLock{l: scene.Unlocked}}
	if lockInstead(log, seated, dir, sock); seated.count() != 0 {
		t.Error("locked the desktop in front of the machine")
	}

	// A note of an older version is next to its socket, and does not name it
	h.keepNote(time.Time{})
	d.lock.set(scene.Unlocked)
	if lockInstead(log, d, t.TempDir(), filepath.Join(t.TempDir(), "s"), sock+"-default"); d.count() != 2 {
		t.Errorf("%d locks with another name for the socket", d.count())
	}

	// The socket is in another directory, and only settings that cannot be read say where: its note is with the others
	far := filepath.Join(t.TempDir(), "s")
	other := &helper{log: log, after: afterUse{mode: lockHeadless, sock: far, note: lockNote(dir, far)}}
	if filepath.Dir(other.after.note) != dir || other.after.note == lockNote(dir, sock) {
		t.Fatalf("note at %s", other.after.note)
	}
	other.keepNote(time.Time{})
	d.lock.set(scene.Unlocked)
	if l, err = ipc.Listen(far); err != nil {
		t.Fatal(err)
	}
	if lockInstead(log, d, dir, sock); d.count() != 2 {
		t.Error("locked under a helper that is running on another socket")
	}
	l.Close()
	if lockInstead(log, d, dir, sock); d.count() != 3 {
		t.Errorf("%d locks with a socket that nobody names", d.count())
	}

	// A link in the place of the note is not written through
	victim := filepath.Join(t.TempDir(), "victim")
	if err := errors.Join(os.WriteFile(victim, []byte("x"), 0o600), os.Symlink(victim, other.after.note)); err != nil {
		t.Fatal(err)
	}
	other.keepNote(time.Now())
	if b, _ := os.ReadFile(victim); string(b) != "x" {
		t.Errorf("wrote through a link: %q", b)
	}
	os.Remove(other.after.note)
	// systemd does not start it again: it tries more than once itself, and then leaves the note
	h.keepNote(time.Time{})
	bad := &fakeDesk{ignored: true, lock: &fakeLock{l: scene.Unlocked}}
	if lockInstead(log, bad, dir, sock); bad.count() != lockTries {
		t.Errorf("%d tries", bad.count())
	}
	if _, _, ok := readNote(lockNote(dir, sock)); !ok {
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

// The device is told when its user cannot count on the lock
func TestLockAfterUseTellsDevice(t *testing.T) {
	for name, c := range map[string]struct {
		mode string
		desk *fakeDesk
		want string
	}{
		"a headless session":  {lockHeadless, &fakeDesk{}, ""},
		"in front":            {lockHeadless, &fakeDesk{seated: true}, ipc.NoLockSeated},
		"one of each":         {lockHeadless, &fakeDesk{seatErr: scene.ErrWhichDesktop}, ipc.NoLockUnclear},
		"no answer":           {lockHeadless, &fakeDesk{seatErr: errors.New("no logind")}, ipc.NoLockUnclear},
		"the setting is off":  {lockOff, &fakeDesk{seated: true}, ""},
		"could not be locked": {lockHeadless, &fakeDesk{ignored: true}, ipc.NoLockFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLockEnv(t, c.mode, c.desk)
			e.reconnect(ipc.CapNoLock)
			e.start()
			if c.want == ipc.NoLockFailed { // known after the first use only
				e.noneOf(ipc.CtrlNoLock, 50*time.Millisecond)
				e.send(ipc.CtrlCaptureStop)
				e.logged("GNOME did not lock")
				e.send(ipc.CtrlCaptureStart)
			}
			if c.want == "" {
				e.noneOf(ipc.CtrlNoLock, 200*time.Millisecond)
			} else if r := e.waitFor(ipc.CtrlNoLock).Reason; r != c.want {
				t.Errorf("told %q, want %q", r, c.want)
			}
		})
	}
	// A gateway of an older version would close the connection
	e := newLockEnv(t, lockHeadless, &fakeDesk{seated: true})
	e.start()
	e.noneOf(ipc.CtrlNoLock, 200*time.Millisecond)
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
