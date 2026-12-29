package ibus

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Registered is a connection that registered the engine (implemented by *Bus; unit tests use a fake).
type Registered interface {
	API
	FocusBus
	Alive() bool
	Close() error
}

// Plain is a connection that does not register the engine (used to check and reset the global engine, and to restore
// it at startup).
type Plain interface {
	API
	Close() error
}

// Keeper keeps the connection that registered the engine for as long as helper-linux runs (decided 2026-12-15).
//
// The global engine is switched (to y2-remote-commit and back) only when screen sharing starts (Start) and ends
// (Stop); the connection is not closed. Closing the registering connection makes ibus-daemon unset the global engine
// because it cannot find engines missing from the registration list (xkb:* etc.) (docs/ARCHITECTURE.md), so a normal
// disconnect never goes through that path. Only when helper-linux exits and closes the connection (Close), and at the
// next start after an abnormal exit (Recover), is the engine checked and reset with a non-registering connection.
type Keeper struct {
	Connect func(onChanged func(string)) (Registered, error) // creates a registering connection
	Dial    func() (Plain, error)                            // creates a non-registering connection
	State   string                                           // record file of the engine name before switching
	Log     *slog.Logger
	// Ensure* are the number and interval of checks with the non-registering connection.
	EnsureTries    int
	EnsureInterval time.Duration
	// FocusWait is the maximum time to wait for focus before delivering committed text.
	FocusWait time.Duration

	mu      sync.Mutex
	conn    Registered
	sw      *Switcher
	active  bool
	before  string // the engine to restore, while there is no connection (reconnect)
	pwWatch func(bool)
	fdWatch func(bool)
}

// Recover restores, with a non-registering connection, the engine that a previous abnormal exit failed to restore
// (called at startup).
func (k *Keeper) Recover() error {
	p, err := k.Dial()
	if err != nil {
		return err
	}
	defer p.Close()
	return (&Switcher{API: p, State: k.State, Log: k.Log}).Recover()
}

// Open creates the registering connection if there is none (or it dropped). Called at startup and when screen
// sharing starts.
func (k *Keeper) Open() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.openLocked()
}

func (k *Keeper) openLocked() error {
	if k.conn != nil && k.conn.Alive() {
		return nil
	}
	if k.conn != nil {
		k.Log.Warn("IBus connection had dropped; reconnecting (ibus-daemon restart, etc.)")
		k.conn.Close()
		k.conn, k.sw = nil, nil
		if k.pwWatch != nil {
			k.pwWatch(false) // the fields of the old connection are gone
		}
		if k.fdWatch != nil {
			k.fdWatch(false)
		}
	}
	c, err := k.Connect(k.onChanged)
	if err != nil {
		return err
	}
	k.conn = c
	k.sw = &Switcher{API: c, State: k.State, Log: k.Log}
	if pb, ok := c.(PasswordBus); ok {
		pb.WatchPassword(k.pwWatch)
	}
	if fb, ok := c.(FieldBus); ok {
		fb.WatchField(k.fdWatch)
	}
	k.Log.Info("registered engine y2-remote-commit with IBus (kept registered until helper-linux exits)")
	return nil
}

// PasswordBus reports whether the focused input field is a password or PIN field (implemented by *Bus).
type PasswordBus interface {
	Password() bool
	AwaitPassword(d time.Duration) bool // waits up to d for Password to become true, and returns it
	SettlePassword()                    // waits while Password is about to change
	WatchPassword(fn func(bool))
	BeginLook() // until EndLook, WatchPassword reports no changes
	EndLook()   // reports what changed
}

// WatchPassword sets fn to be called whenever the focused field becomes or stops being a password or PIN field (also
// on later reconnections; nil stops), and returns the current state (false if not connected).
func (k *Keeper) WatchPassword(fn func(bool)) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pwWatch = fn
	if pb, ok := k.conn.(PasswordBus); ok && k.conn != nil {
		pb.WatchPassword(fn)
		return pb.Password()
	}
	return false
}

// FieldBus tells whether a text field has the focus (implemented by *Bus).
type FieldBus interface {
	WatchField(fn func(bool))
}

// WatchField sets fn to be called whenever a text field gets the focus or none has it any more, and at once if one has it
// (also on later reconnections; nil stops).
func (k *Keeper) WatchField(fn func(bool)) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.fdWatch = fn
	if fb, ok := k.conn.(FieldBus); ok && k.conn != nil {
		fb.WatchField(fn)
	}
}

func (k *Keeper) onChanged(name string) {
	k.mu.Lock()
	active, sw := k.active, k.sw
	k.mu.Unlock()
	if active && name != EngineName && sw != nil && sw.changedOutside() {
		// At Debug: with GNOME Shell this tells when a password field got the focus
		k.Log.Debug("IBus global engine changed (will switch back to y2-remote-commit before the next committed text)", "engine", name)
	}
}

// Start switches the global engine to y2-remote-commit when screen sharing starts and returns where committed text is
// delivered.
func (k *Keeper) Start() (*Committer, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.openLocked(); err != nil {
		return nil, err
	}
	if err := k.sw.Activate(); err != nil {
		return nil, err
	}
	k.active = true
	return &Committer{Bus: k.conn, Switcher: k.sw, FocusWait: k.FocusWait, Reconnect: k.reconnect}, nil
}

// reconnect connects again while screen sharing goes on, after ibus-daemon was restarted, and switches the engine again.
func (k *Keeper) reconnect() (Registered, *Switcher, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.active {
		return nil, nil, errors.New("screen sharing has ended")
	}
	if k.sw != nil {
		k.before = k.sw.before
	}
	if err := k.openLocked(); err != nil {
		return nil, nil, err
	}
	k.sw.before = k.before
	if err := k.sw.Activate(); err != nil {
		return nil, nil, err
	}
	return k.conn, k.sw, nil
}

// Stop restores the global engine when screen sharing ends. The registering connection is not closed.
func (k *Keeper) Stop() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.stopLocked()
}

func (k *Keeper) stopLocked() error {
	if !k.active {
		return nil
	}
	k.active = false
	if k.sw == nil { // reconnect failed: GNOME Shell selects its input source in the new ibus-daemon
		return nil
	}
	restored, err := k.sw.Restore()
	if err != nil {
		return err
	}
	if restored != "" {
		// The connection is not closed, so it should not be unset, but check just in case (set it again if unset)
		return EnsureEngine(k.conn, restored, k.EnsureTries, k.EnsureInterval, k.Log)
	}
	return nil
}

// Close is called when helper-linux exits: it restores the engine if switched, closes the registering connection,
// and checks with a non-registering connection that the global engine is still set (setting it again if not).
func (k *Keeper) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.conn == nil {
		return nil
	}
	var errs []error
	if err := k.stopLocked(); err != nil {
		errs = append(errs, err)
	}
	cur, err := k.conn.GlobalEngine()
	if err != nil {
		cur = ""
	}
	k.conn.Close()
	k.conn, k.sw = nil, nil
	if cur == "" || cur == EngineName {
		// The restore target is unknown (a record that could not be restored is used by Recover at the next start)
		return errors.Join(errs...)
	}
	p, err := k.Dial()
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("cannot check the IBus engine: %w", err))...)
	}
	defer p.Close()
	if err := EnsureEngine(p, cur, k.EnsureTries, k.EnsureInterval, k.Log); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
