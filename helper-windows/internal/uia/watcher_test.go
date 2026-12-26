package uia

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func start(t *testing.T, query func() (bool, error)) *Watcher {
	w := newWatcher(query)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() {
		cancel()
		time.Sleep(time.Hour) // of the bubble's clock: a query that is still running ends
	})
	go w.run(ctx)
	return w
}

// A fresh answer comes from a query that started after the call, also while an older one is running
func TestFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var password atomic.Bool
		w := start(t, func() (bool, error) {
			p := password.Load()
			time.Sleep(50 * time.Millisecond)
			return p, nil
		})
		w.PasswordFocused(false) // starts a query that sees no password field
		synctest.Wait()
		password.Store(true)
		if !w.PasswordFocused(true) {
			t.Fatal("the answer of the older query was used")
		}
	})
}

// Without fresh the last answer is returned at once, and an old one is refreshed in the background, one query at a time
func TestCached(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		w := start(t, func() (bool, error) { n.Add(1); time.Sleep(time.Second); return true, nil })
		time.Sleep(time.Second)
		begin := time.Now()
		for range 5 {
			if w.PasswordFocused(false) {
				t.Fatal("answered before the query")
			}
		}
		if time.Since(begin) != 0 {
			t.Fatal("waited")
		}
		time.Sleep(1010 * time.Millisecond)
		if !w.PasswordFocused(false) || n.Load() != 1 {
			t.Fatalf("queries %d, want 1 and its answer", n.Load())
		}
		synctest.Wait()
		if n.Load() != 1 {
			t.Fatal("a recent answer was refreshed")
		}
		time.Sleep(2 * maxAge)
		w.PasswordFocused(false)
		synctest.Wait()
		if n.Load() != 2 {
			t.Fatal("an old answer was not refreshed")
		}
	})
}

// A program that does not respond holds up a caller only for a moment, and the last answer stands meanwhile
func TestHung(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var hang atomic.Bool
		w := start(t, func() (bool, error) {
			if hang.Load() {
				time.Sleep(time.Minute)
			}
			return true, nil
		})
		w.PasswordFocused(true)
		hang.Store(true)
		begin := time.Now()
		if !w.PasswordFocused(true) {
			t.Fatal("the last answer was dropped")
		}
		if d := time.Since(begin); d != freshWait {
			t.Fatalf("waited %v", d)
		}
	})
}

// Errors keep the last answer for a moment only: a stuck answer would refuse the clipboard for good
func TestErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fail atomic.Bool
		w := start(t, func() (bool, error) {
			if fail.Load() {
				return false, errors.New("no element")
			}
			return true, nil
		})
		if !w.PasswordFocused(true) {
			t.Fatal("not detected")
		}
		fail.Store(true)
		if !w.PasswordFocused(true) {
			t.Fatal("dropped at the first error")
		}
		time.Sleep(keepOnError + time.Second)
		if w.PasswordFocused(true) {
			t.Fatal("kept for good")
		}
	})
}
