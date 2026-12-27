// Package indicator shows the person at the computer that its screen is being shared, with a button that stops it
// (docs/HELPER-WINDOWS.md section 11).
//
// The sign is a small window of the user helper itself, on the user's desktop, with the rights of the signed-in user.
// The program that shares this desktop is therefore the one that shows the sign: ending one ends the other, and there is
// no channel between them that another program could use. All the button can do is stop. The secure helper shares only
// the lock screen and UAC prompts, without a sign.
package indicator

import (
	"context"
	"errors"
	"time"
)

// Sign is the window. Its methods may be called from any goroutine.
type Sign interface {
	// Check puts the sign right if something hid, moved or changed it, and reports whether it had to. An error means
	// that it still cannot be seen.
	Check() (repaired bool, err error)
	// Close removes it.
	Close()
}

// How often Watch looks, and for how long the sign may be missing before sharing has to stop.
const (
	Every = 500 * time.Millisecond
	Grace = 3 * time.Second
)

// errRepaired: something hides the sign again after every look.
var errRepaired = errors.New("the sign is hidden or changed again and again")

// Watch checks the sign until ctx ends (nil), or until no look has found it as it should be for grace (the reason): it
// could not be seen, or it had to be put right every time. While paused reports true, another desktop is in front (the
// lock screen, a UAC prompt): nothing on the user's desktop can be seen then, so that time does not count, but the time
// before it still does.
func Watch(ctx context.Context, s Sign, paused func() bool, every, grace time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	var missing time.Duration // since the last good look, without the pauses
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if paused() {
			last = time.Now()
			continue
		}
		repaired, err := s.Check()
		now := time.Now()
		missing += now.Sub(last)
		last = now
		switch {
		case err == nil && !repaired:
			missing = 0
		case missing < grace:
		case err == nil:
			return errRepaired
		default:
			return err
		}
	}
}
