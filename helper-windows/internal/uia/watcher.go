// Package uia tells whether the keyboard focus is in a password field, with UI Automation (docs/HELPER-WINDOWS.md
// section 5). Nothing else about the focused element is read.
package uia

import (
	"context"
	"sync"
	"time"
)

const (
	// maxAge is how old an answer may be before a new one is looked for in the background
	maxAge = 100 * time.Millisecond
	// freshWait is how long a caller that needs a fresh answer waits for it. A program that does not respond must not
	// hold up the input
	freshWait = 150 * time.Millisecond
	// keep is how long the last answer stands while there is no new one. After that it is not known
	keep = 2 * time.Second
)

// Watcher keeps the last answer. The queries run one at a time on their own goroutine, because the program that has
// the focus answers them and may take long.
type Watcher struct {
	query func() (bool, error)
	kick  chan struct{}

	mu       sync.Mutex
	password bool
	known    time.Time     // when password was last read
	failed   bool          // the last query ended with an error
	tried    time.Time     // when the last query ended
	asked    uint64        // number of the last request
	answered uint64        // requests up to this one are answered by a query that started after them
	changed  chan struct{} // closed when answered moves
}

func newWatcher(query func() (bool, error)) *Watcher {
	return &Watcher{query: query, kick: make(chan struct{}, 1), changed: make(chan struct{})}
}

// run answers requests until ctx ends.
func (w *Watcher) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.kick:
		}
		w.mu.Lock()
		upTo := w.asked
		w.mu.Unlock()
		password, err := w.query()
		now := time.Now()
		w.mu.Lock()
		if err == nil {
			w.password, w.known = password, now
		}
		w.failed, w.tried = err != nil, now
		w.answered = upTo
		close(w.changed)
		w.changed = make(chan struct{})
		w.mu.Unlock()
	}
}

// ask requests a query. The caller holds mu.
func (w *Watcher) ask() uint64 {
	w.asked++
	select {
	case w.kick <- struct{}{}:
	default: // one is waiting to start already, and it will cover this request
	}
	return w.asked
}

// last returns the last answer while it stands. The caller holds mu.
func (w *Watcher) last() (password, known bool) {
	if time.Since(w.known) > keep {
		return false, false
	}
	return w.password, true
}

// PasswordFocused reports whether the focus is in a password field; known is false if that cannot be told. With fresh
// it waits (shortly) for a query that starts now. If that gives no answer, the focus may have moved since the last one,
// so only a last answer of "password field" still counts. Otherwise it returns the last answer at once and refreshes it
// in the background when it is old.
func (w *Watcher) PasswordFocused(fresh bool) (password, known bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !fresh {
		if w.asked == w.answered && time.Since(w.tried) > maxAge {
			w.ask()
		}
		return w.last()
	}
	n := w.ask()
	timeout := time.NewTimer(freshWait)
	defer timeout.Stop()
	for w.answered < n {
		changed := w.changed
		w.mu.Unlock()
		select {
		case <-changed:
			w.mu.Lock()
		case <-timeout.C:
			w.mu.Lock()
			password, _ = w.last()
			return password, password
		}
	}
	if w.failed {
		password, _ = w.last()
		return password, password
	}
	return w.password, true
}
