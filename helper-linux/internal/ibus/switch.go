package ibus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// API reads and writes the global engine (implemented by Bus; unit tests use a fake).
type API interface {
	GlobalEngine() (string, error)
	SetGlobalEngine(name string) error
}

// StatePath is the file that records the engine name before switching ($XDG_STATE_HOME/y2-remote/ibus-engine-before).
func StatePath() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" || !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "y2-remote", "ibus-engine-before"), nil
}

// Switcher switches the global engine to y2-remote-commit and back.
// It records the engine name before switching in a file, so that even if an abnormal exit fails to restore it, it can
// be restored at the next start (Recover).
type Switcher struct {
	API   API
	State string // path of the record file
	Log   *slog.Logger

	mu      sync.Mutex
	before  string // engine name before switching (non-empty only while switched)
	outside string // engine name that Reassert last replaced
	on      bool

	away atomic.Bool // see changedOutside
}

// changedOutside reports whether to log that another engine was selected: once, until logBack. In password fields
// nothing may be logged with every input, so ToPassword does not call logBack there.
func (s *Switcher) changedOutside() bool { return !s.away.Swap(true) }

// logBack logs that Reassert switched back.
func (s *Switcher) logBack() {
	s.mu.Lock()
	was := s.outside
	s.mu.Unlock()
	s.away.Store(false)
	s.Log.Warn("IBus global engine was changed from outside; switched back to y2-remote-commit", "was", orNone(was))
}

// Recover restores the global engine to the recorded value if a previous run failed to restore it.
// It restores only when the current global engine is y2-remote-commit or unset (if the user has selected another
// input source since then, that choice is respected and not overwritten). The record is removed.
func (s *Switcher) Recover() error {
	b, err := safefile.ReadFile(s.State)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	before := strings.TrimSpace(string(b))
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return fmt.Errorf("cannot read the current global engine: %w", err)
	}
	switch {
	case before == "" || before == EngineName:
		s.Log.Warn("IBus engine record from the previous run is invalid; removing it without restoring", "record", before)
	case cur == EngineName || cur == "":
		if err := s.API.SetGlobalEngine(before); err != nil {
			return fmt.Errorf("cannot restore the IBus engine the previous run failed to restore: %w", err)
		}
		s.Log.Warn("restored the IBus engine the previous run failed to restore", "engine", before, "was", orNone(cur))
	default:
		s.Log.Info("found an IBus engine record from the previous run, but another engine is selected now; not restoring",
			"record", before, "current", cur)
	}
	return os.Remove(s.State)
}

// Activate records the current global engine and then switches to y2-remote-commit. Does nothing if already
// switched.
func (s *Switcher) Activate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on {
		return nil
	}
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return fmt.Errorf("cannot read the current global engine: %w", err)
	}
	if cur == EngineName || cur == "" {
		// Our own engine is still selected (for example Recover could not restore it), or ibus-daemon was just
		// restarted. Without an engine from before that, the restore target is unknown
		cur = s.before
	}
	if err := writeState(s.State, cur); err != nil {
		return fmt.Errorf("cannot record the engine name before switching: %w", err)
	}
	if err := s.API.SetGlobalEngine(EngineName); err != nil {
		_ = os.Remove(s.State)
		return fmt.Errorf("cannot switch the global engine: %w", err)
	}
	s.before, s.on = cur, true
	s.away.Store(false)
	s.Log.Info("switched the IBus global engine (Japanese conversion with the local keyboard is unavailable while connected)",
		"engine", EngineName, "before", orNone(cur))
	return nil
}

// Reassert switches back to y2-remote-commit if the global engine was changed from outside while switched (called
// right before delivering committed text). Returns true if it switched back; the caller logs that (logBack), unless the
// text goes to a password field.
func (s *Switcher) Reassert() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return false, errors.New("global engine is not switched")
	}
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return false, err
	}
	if cur == EngineName {
		return false, nil
	}
	if err := s.API.SetGlobalEngine(EngineName); err != nil {
		return false, err
	}
	s.outside = cur
	return true, nil
}

// Yield selects the engine again that Reassert last replaced, if it is a plain keyboard layout ("xkb:…"), and reports
// whether it did.
func (s *Switcher) Yield() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on && strings.HasPrefix(s.outside, "xkb:") && s.API.SetGlobalEngine(s.outside) == nil
}

// replacedLayout reports whether the engine that Reassert last replaced is a plain keyboard layout, as GNOME Shell selects
// for password fields.
func (s *Switcher) replacedLayout() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.HasPrefix(s.outside, "xkb:")
}

// Restore switches back to the engine from before switching and removes the record. Returns the name of the engine
// restored ("" if nothing was restored). Does nothing if not switched. May be called any number of times.
func (s *Switcher) Restore() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return "", nil
	}
	s.on = false
	before := s.before
	s.before = ""
	target := before
	if target == "" {
		// No engine was set before switching (the restore target is unknown). The user has to select the input source
		// again
		s.Log.Warn("no IBus engine was set before switching, so there is nothing to restore; please select the input source again")
		return "", os.Remove(s.State)
	}
	cur, err := s.API.GlobalEngine()
	if err == nil && cur != EngineName && cur != "" {
		// The user selected another input source while switched. That choice is respected
		s.Log.Info("IBus global engine has already changed to another one; not restoring", "current", cur, "before", before)
		return "", os.Remove(s.State)
	}
	if err := s.API.SetGlobalEngine(target); err != nil {
		// Keep the record and leave it to Recover at the next start
		return "", fmt.Errorf("cannot restore the IBus engine (it will be restored at the next start): %w", err)
	}
	s.Log.Info("restored the IBus global engine", "engine", target)
	return target, os.Remove(s.State)
}

// EnsureEngine checks that the global engine stays target (tries times, every interval).
// If it is unset or y2-remote-commit, it sets target again. If the user selected another engine, it does nothing.
// This is needed because the global engine sometimes gets unset on the desktop ibus-daemon after closing the
// registering connection (measured 2026-12-15).
func EnsureEngine(api API, target string, tries int, interval time.Duration, log *slog.Logger) error {
	var last error
	for i := 0; i < tries; i++ {
		time.Sleep(interval)
		cur, err := api.GlobalEngine()
		if err != nil {
			last = err
			continue
		}
		switch cur {
		case target:
			if i > 0 {
				log.Info("confirmed that the IBus global engine is back", "engine", target)
			}
			return nil
		case "", EngineName:
			log.Warn("IBus global engine was unset; setting it again", "engine", target, "current", orNone(cur))
			if err := api.SetGlobalEngine(target); err != nil {
				last = err
			}
		default:
			log.Info("IBus global engine has changed to one the user selected; leaving it", "current", cur)
			return nil
		}
	}
	if last == nil {
		last = errors.New("it does not come back even after setting it again")
	}
	return fmt.Errorf("cannot restore the IBus global engine to %s: %w", target, last)
}

// writeState records the engine name (0600 in a 0700 directory of ours; a symbolic link is refused).
func writeState(path, engine string) error {
	return safefile.WriteFileAtomic(path, []byte(engine+"\n"))
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// ---- Committed text input ----

// FocusBus is where committed text is delivered (focus of the registered engine and CommitText; implemented by Bus).
type FocusBus interface {
	WaitFocus(d time.Duration) bool
	Focused() bool
	Commit(text string) error
}

// Committer enters committed text through the IBus engine (satisfies inject.TextCommitter).
type Committer struct {
	Bus      FocusBus
	Switcher *Switcher
	// FocusWait is the maximum time to wait for focus after switching the engine back.
	FocusWait time.Duration
	// OnReassert is called when the global engine was changed from outside and switched back to y2-remote-commit (may
	// be nil). helper-linux sends ime_reverted to the gateway to tell the client to use its local IME (added
	// 2026-12-19)
	OnReassert func()
	// Reconnect connects again after ibus-daemon was restarted (may be nil).
	Reconnect func() (Registered, *Switcher, error)

	pauseUntil  time.Time // see noAnswerPause
	sawPassword bool      // the last LookField saw a password field
}

// ErrPasswordField means that a password field got the focus just before the text was delivered: nothing was entered.
var ErrPasswordField = errors.New("a password field has the focus")

// ToPassword reports whether committed text would go to a password or PIN field, where it is to be typed as keys. Call it
// before deciding how to enter the text. The field is only known while y2-remote-commit is the engine, so that is
// switched back first if it was changed from outside. For a password field the other keyboard layout is then selected
// again: GNOME Shell would do so with the first key, and keys typed while the engine changes can get lost or swapped.
//
// Looking leaves no trace of a password field: it is not logged, and WatchPassword does not report the short moment.
// Both would happen with every text, so that the characters could be counted.
//
// moved is when a click or a key was sent last that can move the focus. What the application says about the field
// arrives a little later, and Chromium takes it back for a few milliseconds with every character (passwordHold): so soon
// after moved or after switching back, "no password field" counts only if it stays so for fieldWait.
//
// If ibus-daemon does not answer or is gone, the field is taken for a password field: nothing goes through the clipboard
// then. It is not asked again for noAnswerPause, so that what comes after the text (also the release of what is held
// down) does not wait for every text.
func (c *Committer) ToPassword(moved time.Time) bool {
	if time.Now().Before(c.pauseUntil) {
		return true
	}
	if r, ok := c.Bus.(Registered); ok && c.Reconnect != nil && !r.Alive() {
		start := time.Now()
		bus, sw, err := c.Reconnect()
		if err != nil {
			c.pauseUntil = time.Now().Add(max(reconnectPause, 5*time.Since(start)))
			return true
		}
		c.Bus, c.Switcher = bus, sw
		// GNOME Shell connects again too, in a second or two. The field is not known before
		c.pauseUntil = time.Now().Add(reconnectPause)
		return true
	}
	pb, ok := c.Bus.(PasswordBus)
	if !ok {
		return false
	}
	pb.BeginLook()
	defer pb.EndLook()
	switched := false
	if d := fieldWait - time.Since(moved); d > 0 {
		pb.AwaitPassword(min(d, fieldWait))
	}
	for range 3 { // the engine can be changed again while waiting
		re, err := c.Switcher.Reassert()
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				c.pauseUntil = time.Now().Add(noAnswerPause)
			}
			return true
		}
		if re {
			switched = true
			c.Bus.WaitFocus(c.FocusWait)
			pb.AwaitPassword(fieldWait)
		}
		if !pb.Password() {
			if switched {
				c.Switcher.logBack()
				if c.OnReassert != nil {
					c.OnReassert()
				}
			}
			return false
		}
		pb.SettlePassword()
		if !pb.Password() {
			continue
		}
		if switched {
			c.Switcher.changedOutside() // Yield is not to be logged
			if c.Switcher.Yield() {
				time.Sleep(yieldWait)
			}
		}
		return true
	}
	return true
}

// fieldWait is how long an application may take to say that a field is for passwords (ToPassword).
const fieldWait = 150 * time.Millisecond

// noAnswerPause is how long ToPassword does not ask ibus-daemon again after it did not answer.
const noAnswerPause = 10 * time.Second

// reconnectPause is how long at least every text is handled as for a password field after connecting again, or trying to.
const reconnectPause = 2 * time.Second

// yieldWait is waited after Yield before keys are typed.
const yieldWait = 100 * time.Millisecond

// CommitText delivers committed text. If the global engine was changed from outside, it is switched back first.
func (c *Committer) CommitText(text string) error {
	re, err := c.Switcher.Reassert()
	if err != nil {
		return err
	}
	if re {
		c.Switcher.logBack()
		if c.OnReassert != nil {
			c.OnReassert()
		}
	}
	if re || !c.Bus.Focused() {
		c.Bus.WaitFocus(c.FocusWait)
	}
	if c.PasswordNow() {
		return ErrPasswordField // since ToPassword was asked
	}
	if !c.Bus.Focused() {
		return ErrNoFocus
	}
	return c.Bus.Commit(text)
}

// PasswordNow reports whether a password field has the focus at this moment, without waiting for anything: the last
// look right before entering text that ToPassword said was not for one.
func (c *Committer) PasswordNow() bool {
	pb, ok := c.Bus.(PasswordBus)
	return ok && pb.Password()
}
