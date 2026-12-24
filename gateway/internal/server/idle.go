package server

import (
	"fmt"
	"math"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
)

// Idle disconnect (added 2026-12-19). When there is no input from the client (including pointer movement;
// rtc.Peer.LastInput) for IdleTimeout, the gateway closes the connection. IdleWarn before closing, it sends the client
// a warning (idle_warning). If input arrives after the warning, the warning is withdrawn (idle_cleared) and the timer
// starts over.

// Default durations (defaults of the gateway flags -idle-timeout and -idle-warn)
const (
	DefaultIdleTimeout = 30 * time.Minute
	DefaultIdleWarn    = time.Minute
	// MinIdleTimeout is the minimum duration when idle disconnect is enabled (lower bound when tests shorten it)
	MinIdleTimeout = 4 * time.Second
)

// ValidateIdle checks the idle disconnect durations. A timeout of 0 means disabled (warn is not checked).
func ValidateIdle(timeout, warn time.Duration) error {
	if timeout == 0 {
		return nil
	}
	if timeout < MinIdleTimeout {
		return fmt.Errorf("idle timeout must be at least %v, or 0 (disabled) (given: %v)", MinIdleTimeout, timeout)
	}
	if warn <= 0 || warn >= timeout {
		return fmt.Errorf("idle warning must be longer than 0 and shorter than the idle timeout (%v) (given: %v)", timeout, warn)
	}
	return nil
}

// EffectiveIdle derives and checks the durations actually used from the given ones (gateway -idle-timeout, -idle-warn
// and check-idle). A timeout of 0 means disabled (warn becomes 0). If warn is longer than half the timeout, it is
// reduced to half.
func EffectiveIdle(timeout, warn time.Duration) (time.Duration, time.Duration, error) {
	if timeout == 0 {
		return 0, 0, nil
	}
	warn = min(warn, timeout/2)
	if err := ValidateIdle(timeout, warn); err != nil {
		return 0, 0, err
	}
	return timeout, warn, nil
}

// DescribeIdle describes the idle disconnect setting (for the log and the check-idle output)
func DescribeIdle(timeout, warn time.Duration) string {
	if timeout == 0 {
		return "disabled (never disconnect)"
	}
	return fmt.Sprintf("disconnect after %v (warn %v before)", timeout, warn)
}

// DefaultHostLayout is the default host keyboard layout (-host-layout).
const DefaultHostLayout = "us"

// validHostLayouts are the keyboard layouts web/keyinput.js knows.
var validHostLayouts = map[string]bool{"us": true, "jp": true}

type idleAction int

const (
	idleNone   idleAction = iota
	idleWarn              // send a warning (with the remaining time)
	idleClear             // withdraw the warning (input arrived after the warning)
	idleExpire            // close the connection
)

// idleWatch holds the idle state of one connection (whether a warning was sent). Used from a single goroutine
// (watchSession).
type idleWatch struct {
	timeout, warn time.Duration
	warned        bool
}

// step decides what to do from the current time and the time of the last input. remaining is the time left before
// disconnecting (for a warning).
func (w *idleWatch) step(now, last time.Time) (act idleAction, remaining time.Duration) {
	if w.timeout <= 0 {
		return idleNone, 0
	}
	idle := auth.Elapsed(now, last)
	switch {
	case idle >= w.timeout:
		return idleExpire, 0
	case idle >= w.timeout-w.warn:
		if w.warned {
			return idleNone, 0
		}
		w.warned = true
		return idleWarn, w.timeout - idle
	case w.warned:
		w.warned = false
		return idleClear, 0
	}
	return idleNone, 0
}

// idleWarningMsg is the warning to the client (control channel). remaining_s is the number of seconds left before
// disconnecting (rounded up)
func idleWarningMsg(remaining, timeout time.Duration) map[string]any {
	return map[string]any{"type": "idle_warning", "remaining_s": int(math.Ceil(remaining.Seconds())), "timeout_s": int(timeout.Seconds())}
}

// idleMinutes formats a duration for the disconnect notice (minutes if it is a whole number of minutes of at least
// 1 minute, otherwise seconds)
func idleMinutes(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		n := int(d / time.Minute)
		if n == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", n)
	}
	n := int(d.Round(time.Second) / time.Second)
	if n == 1 {
		return "1 second"
	}
	return fmt.Sprintf("%d seconds", n)
}
