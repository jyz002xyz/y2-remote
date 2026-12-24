package auth

import "time"

// The monotonic clock that Go compares times with stands still while the machine is suspended (on Linux), and the wall
// clock can be set back. A time limit counts as passed when either clock says so.

// since returns the time from t to now by the clock on which more time has passed.
func since(now, t time.Time) time.Duration {
	return max(now.Sub(t), now.Round(0).Sub(t.Round(0))) // Round(0) strips the monotonic reading
}

// Elapsed is since for the other time limits of the gateway (the idle disconnect).
func Elapsed(now, t time.Time) time.Duration { return since(now, t) }

// passed reports whether the deadline is over by either clock.
func passed(now, deadline time.Time) bool {
	return since(now, deadline) >= 0
}
