//go:build windows

package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procOpenInputDesktop         = user32.NewProc("OpenInputDesktop")
	procCloseDesktop             = user32.NewProc("CloseDesktop")
	procGetUserObjectInformation = user32.NewProc("GetUserObjectInformationW")
	procSetThreadDesktop         = user32.NewProc("SetThreadDesktop")
)

const (
	uoiName = 2
	// desktopAll is every DESKTOP_* right (DESKTOP_READOBJECTS ... DESKTOP_SWITCHDESKTOP); SendInput and
	// SetThreadDesktop on the Winlogon desktop need read, write and journal-playback rights
	desktopAll  = 0x01ff
	desktopRead = 0x0001 // DESKTOP_READOBJECTS (enough to read the name)
)

func openInput(access uint32) (windows.Handle, error) {
	h, _, err := procOpenInputDesktop.Call(0, 0, uintptr(access))
	if h == 0 {
		return 0, fmt.Errorf("OpenInputDesktop: %w", err)
	}
	return windows.Handle(h), nil
}

func closeDesktop(h windows.Handle) { _, _, _ = procCloseDesktop.Call(uintptr(h)) }

// objectName returns the name of a desktop handle.
func objectName(h windows.Handle) (string, error) {
	var buf [256]uint16
	var need uint32
	r, _, err := procGetUserObjectInformation.Call(uintptr(h), uoiName, uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)*2), uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return "", fmt.Errorf("GetUserObjectInformation: %w", err)
	}
	return windows.UTF16ToString(buf[:]), nil
}

// InputDesktopName returns the name of the desktop that receives input ("Default", "Winlogon", ...).
func InputDesktopName() (string, error) {
	h, err := openInput(desktopRead)
	if err != nil {
		return "", err
	}
	defer closeDesktop(h)
	return objectName(h)
}

// Poll reads the input desktop every interval (100 ms in the design) and records whether it is the secure desktop in
// st, until ctx ends. Changes are logged at Debug only: the event log can be read by the other users of the machine,
// and the changes tell when it was locked.
func Poll(ctx context.Context, st *State, interval time.Duration, log *slog.Logger) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		name, err := InputDesktopName()
		if secure, ok := Classify(name, err); ok {
			if st.Set(secure) {
				log.Debug("input desktop changed", "secure_desktop", secure)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Thread is an OS thread that runs functions on the current input desktop. SetThreadDesktop applies to one OS thread,
// and goroutines move between threads, so every injection of the secure helper goes through one locked thread. The
// thread has no windows or hooks (SetThreadDesktop fails otherwise).
type Thread struct {
	work       chan job
	onlySecure bool
	other      func() bool
}

// jobMode says on which input desktops a job runs.
type jobMode int

const (
	modeAllowed   jobMode = iota // the secure desktop, or another one while other() is true (all of them without onlySecure)
	modeOtherOnly                // only a desktop other than the secure one, and only while other() is true
	modeAny                      // any input desktop (a probe that injects nothing)
)

type job struct {
	f    func(secure bool)
	mode jobMode
	errc chan error
}

// ErrNotSecure means the input desktop is not the secure desktop, so a thread created with onlySecure did not run the
// function (the SYSTEM helper injects into the normal desktop only while an elevated window is in front, D25).
var ErrNotSecure = errors.New("the input desktop is not the secure desktop")

// ErrNotOther means a function meant only for the normal desktop with an elevated window in front was not run.
var ErrNotOther = errors.New("the input desktop is not the normal desktop with an elevated window in front")

// NewThread starts the thread. It runs until ctx ends. With onlySecure, functions run only while the input desktop is
// the secure desktop (the secure helper), or, if other is not nil, while another desktop is the input desktop and
// other returns true. other is called on the thread after it attached to the input desktop, right before each
// function (decision D25: whether the foreground window is an elevated program's).
func NewThread(ctx context.Context, log *slog.Logger, onlySecure bool, other func() bool) *Thread {
	t := &Thread{work: make(chan job), onlySecure: onlySecure, other: other}
	go t.loop(ctx, log)
	return t
}

// otherAllowed reports whether a function may run on a desktop that is not the secure one (called on the thread).
func (t *Thread) otherAllowed() bool { return t.other != nil && t.other() }

// followWarnAfter is how long attaching to the input desktop has to fail before there is a warning.
const followWarnAfter = 10 * time.Second

func (t *Thread) loop(ctx context.Context, log *slog.Logger) {
	runtime.LockOSThread()
	// The thread is never unlocked: it ends with its desktop attached, and the runtime discards it
	var cur windows.Handle
	var curName string
	var failing time.Time // since when follow fails
	warned := false
	for {
		select {
		case <-ctx.Done():
			if cur != 0 {
				closeDesktop(cur)
			}
			return
		case j := <-t.work:
			h, name, err := follow(cur, curName)
			if err != nil {
				// It fails for a moment while the desktops are being switched. Other users can read the event log, which is
				// not to tell when that was
				level := slog.LevelDebug
				switch now := time.Now(); {
				case failing.IsZero():
					failing = now
				case !warned && now.Sub(failing) > followWarnAfter:
					level, warned = slog.LevelWarn, true
				}
				log.Log(ctx, level, "cannot switch the injection thread to the input desktop", "err", err)
				j.errc <- err
				continue
			}
			failing, warned = time.Time{}, false
			if h != cur {
				if cur != 0 {
					closeDesktop(cur)
				}
				cur, curName = h, name
			}
			secure := IsSecure(curName)
			switch j.mode {
			case modeAny:
			case modeOtherOnly:
				if secure || !t.otherAllowed() {
					j.errc <- ErrNotOther
					continue
				}
			default:
				if t.onlySecure && !secure && !t.otherAllowed() {
					j.errc <- ErrNotSecure
					continue
				}
			}
			j.f(secure)
			j.errc <- nil
		}
	}
}

// follow attaches the calling thread to the input desktop if it is not the one in cur (by name).
func follow(cur windows.Handle, curName string) (windows.Handle, string, error) {
	h, err := openInput(desktopAll)
	if err != nil {
		return cur, curName, err
	}
	name, err := objectName(h)
	if err != nil {
		closeDesktop(h)
		return cur, curName, err
	}
	if cur != 0 && name == curName {
		closeDesktop(h)
		return cur, curName, nil
	}
	if r, _, err := procSetThreadDesktop.Call(uintptr(h)); r == 0 {
		closeDesktop(h)
		return cur, curName, fmt.Errorf("SetThreadDesktop: %w", err)
	}
	return h, name, nil
}

// ErrStopped means the thread has ended.
var ErrStopped = errors.New("desktop thread stopped")

// Do runs f on the thread, after attaching it to the current input desktop, and waits for it. It returns an error
// (and does not run f) if the thread cannot attach to the input desktop, or with onlySecure if the input desktop is
// not the secure desktop and other (NewThread) does not allow it.
func (t *Thread) Do(ctx context.Context, f func()) error {
	return t.run(ctx, modeAllowed, func(bool) { f() })
}

// DoOther runs f like Do, but only while the input desktop is not the secure desktop and other (NewThread) returns
// true; otherwise it returns ErrNotOther. Used for what must never reach the secure desktop (Unicode key events).
func (t *Thread) DoOther(ctx context.Context, f func()) error {
	return t.run(ctx, modeOtherOnly, func(bool) { f() })
}

// DoRelease runs f on the thread attached to the current input desktop, whatever it is. Only for injecting releases
// (input.OnlyReleases) of keys and buttons this thread pressed: when the input itself moves the foreground away from an
// elevated window (Win+R, Alt+Tab, a click on the taskbar), the releases that follow must still reach the system, or the
// keys and buttons stay down on the normal desktop. A release presses nothing that the user helper could not.
func (t *Thread) DoRelease(ctx context.Context, f func()) error {
	return t.run(ctx, modeAny, func(bool) { f() })
}

// Probe runs f on the thread attached to the current input desktop, whatever it is, and tells f whether it is the
// secure desktop. f must not inject anything.
func (t *Thread) Probe(ctx context.Context, f func(secure bool)) error {
	return t.run(ctx, modeAny, f)
}

func (t *Thread) run(ctx context.Context, mode jobMode, f func(secure bool)) error {
	j := job{f: f, mode: mode, errc: make(chan error, 1)}
	select {
	case t.work <- j:
	case <-ctx.Done():
		return ErrStopped
	}
	return <-j.errc
}
