// Package scene decides the secure input scene (docs/SECURE-INPUT.md): whether input goes to the lock screen
// (locked), to a password or PIN field (password), to an ordinary place (normal), or whether the lock state cannot be
// determined (unknown).
//
// The lock state comes from a LockSource (D-Bus: org.gnome.ScreenSaver and the logind session's LockedHint); the
// password state comes from the IBus engine (the content type purpose of the focused input field). Nothing about the
// scene or the input is logged.
package scene

import (
	"context"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Lock is the lock state of the host session.
type Lock int

const (
	LockUnknown Lock = iota // neither source could be read
	Unlocked
	Locked
)

// LockSource reads and watches the lock state.
type LockSource interface {
	// Read reads the lock state now (bounded by ctx).
	Read(ctx context.Context) Lock
	// Watch makes fn be called with the new state whenever it changes (from another goroutine).
	Watch(fn func(Lock))
	// Close stops watching.
	Close()
}

// TextReadTimeout bounds the synchronous re-read of the lock state before committed text.
var TextReadTimeout = 300 * time.Millisecond

// Decide returns the scene for a lock state and whether a password field has the focus.
// The lock screen comes first, then password fields; an unknown lock state is reported as unknown.
func Decide(l Lock, password bool) string {
	switch {
	case l == Locked:
		return ipc.SceneLocked
	case password:
		return ipc.ScenePassword
	case l == LockUnknown:
		return ipc.SceneUnknown
	}
	return ipc.SceneNormal
}

// Secure reports whether input in the scene must be typed as keystrokes (locked, password).
func Secure(scene string) bool { return scene == ipc.SceneLocked || scene == ipc.ScenePassword }

// Tracker holds the current scene. Every change is reported to the notify function (in order, while holding the lock
// that guards the scene) and starts a new period; input is decided against the scene at the time of injection.
type Tracker struct {
	src    LockSource
	notify func(scene string)

	mu       sync.Mutex
	lock     Lock
	lockGen  uint64 // counts SetLock
	password bool
	scene    string
	period   uint64
	closed   bool
}

// NewTracker reads the initial lock state, starts watching and reports the initial scene. notify is called with
// every new scene (also the first).
func NewTracker(src LockSource, password bool, notify func(scene string)) *Tracker {
	t := &Tracker{src: src, notify: notify, password: password, period: 1}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	l := src.Read(ctx)
	cancel()
	t.mu.Lock()
	t.lock = l
	t.scene = Decide(l, password)
	t.notify(t.scene)
	t.mu.Unlock()
	src.Watch(t.SetLock)
	return t
}

// SetLock records a new lock state.
func (t *Tracker) SetLock(l Lock) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lock = l
	t.lockGen++
	t.updateLocked()
}

// SetPassword records whether a password or PIN field has the focus.
func (t *Tracker) SetPassword(p bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.password = p
	t.updateLocked()
}

func (t *Tracker) updateLocked() {
	if t.closed {
		return
	}
	s := Decide(t.lock, t.password)
	if s == t.scene {
		return
	}
	t.scene = s
	t.period++
	t.notify(s)
}

// Scene returns the current scene and its period (a number that changes with every scene change).
func (t *Tracker) Scene() (string, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.scene, t.period
}

// SceneForText returns the scene for committed text. If the cached scene is normal, the lock state is read again
// synchronously first (so text typed right after locking, before the signal arrived, is not sent the normal way).
func (t *Tracker) SceneForText() (string, uint64) {
	t.mu.Lock()
	normal := t.scene == ipc.SceneNormal
	gen := t.lockGen
	t.mu.Unlock()
	if normal {
		ctx, cancel := context.WithTimeout(context.Background(), TextReadTimeout)
		l := t.src.Read(ctx)
		cancel()
		t.mu.Lock()
		// A read that failed (unknown) does not override a known state from the signals, and neither does a read that
		// a signal has overtaken
		if l != LockUnknown && t.lockGen == gen {
			t.lock = l
			t.updateLocked()
		}
		t.mu.Unlock()
	}
	return t.Scene()
}

// Close stops watching; no more scenes are reported.
func (t *Tracker) Close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.src.Close()
}
