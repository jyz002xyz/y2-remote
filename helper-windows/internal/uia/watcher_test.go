package uia

import (
	"context"
	"errors"
	"fmt"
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
		if p, known := w.PasswordFocused(true); !p || !known {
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
			if p, known := w.PasswordFocused(false); p || known {
				t.Fatal("answered before the query")
			}
		}
		if time.Since(begin) != 0 {
			t.Fatal("waited")
		}
		time.Sleep(1010 * time.Millisecond)
		if p, known := w.PasswordFocused(false); !p || !known || n.Load() != 1 {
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

// Without a new answer (a program that does not respond, or errors) a caller waits only for a moment. A password field
// seen just before still counts, but not "no password field": the focus may have moved. Later nothing is known
func TestNoAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		delay time.Duration
		err   error
		waits time.Duration
	}{
		"slow":        {200 * time.Millisecond, nil, freshWait},
		"hung":        {time.Minute, nil, freshWait},
		"error":       {0, errors.New("no element"), 0},
		"error, late": {time.Second, errors.New("no element"), freshWait},
	} {
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s after %v", name, before), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var broken atomic.Bool
					w := start(t, func() (bool, error) {
						if !broken.Load() {
							return before, nil
						}
						time.Sleep(c.delay)
						return true, c.err
					})
					if p, known := w.PasswordFocused(true); p != before || !known {
						t.Fatalf("at first: %v %v", p, known)
					}
					broken.Store(true)
					begin := time.Now()
					if p, known := w.PasswordFocused(true); p != before || known != before {
						t.Errorf("fresh: %v %v", p, known)
					}
					if d := time.Since(begin); d != c.waits {
						t.Errorf("waited %v", d)
					}
					if p, known := w.PasswordFocused(false); p != before || !known {
						t.Errorf("not fresh: %v %v", p, known)
					}
					if name == "slow" { // it does answer
						return
					}
					for range 10 { // as the helper asks while the screen is shared
						time.Sleep(keep / 4)
						w.PasswordFocused(false)
					}
					for _, fresh := range []bool{false, true} {
						if p, known := w.PasswordFocused(fresh); p || known {
							t.Errorf("later, fresh %v: %v %v", fresh, p, known)
						}
					}
				})
			})
		}
	}
}
