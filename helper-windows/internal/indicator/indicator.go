// Package indicator shows the person at the computer that its screen is being shared, with a button that stops it
// (docs/HELPER-WINDOWS.md section 11).
//
// The sign is a small window of the user helper itself, on the user's desktop, with the rights of the signed-in user.
// The program that shares the screen is therefore the one that shows the sign: ending one ends the other, and there is
// no channel between them that another program could use. All the button can do is stop.
package indicator

import (
	"context"
	"time"
)

// Sign is the window. Its methods may be called from any goroutine.
type Sign interface {
	// Check puts the sign right if something hid, moved or changed it. An error means that it still cannot be seen.
	Check() error
	// Close removes it.
	Close()
}

// How often Watch looks, and for how long the sign may be missing before sharing has to stop.
const (
	Every = 500 * time.Millisecond
	Grace = 3 * time.Second
)

// Watch checks the sign until ctx ends (nil), or until it could not be seen for grace (the last reason). While paused
// reports true, another desktop is in front (the lock screen, a UAC prompt): nothing on the user's desktop can be seen
// then, so the time does not count.
func Watch(ctx context.Context, s Sign, paused func() bool, every, grace time.Duration) error {
	t := time.NewTicker(every)
	defer t.Stop()
	var since time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		if paused() {
			since = time.Time{}
			continue
		}
		err := s.Check()
		switch {
		case err == nil:
			since = time.Time{}
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= grace:
			return err
		}
	}
}
