package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// How far the helper is trusted (-helper-trust). Normally the helper runs on the gateway's own machine as the same
// person. A helper in another machine, such as a virtual machine used to open untrusted files, may be taken over by
// what runs there. With "low" the gateway then takes less from it:
//
//   - nothing the host copied goes to a device's clipboard by itself: every copy needs a tap (clip_available says so)
//   - its free text (input_echo) is not shown
//   - the keyboard layout is the configured one; what the helper reports is not looked at
//
// What limits how much a helper can send applies to every helper (here and in internal/ipc).
const (
	HelperTrustNormal = "normal"
	HelperTrustLow    = "low"
)

// CheckHelperTrust checks the setting. layoutSet tells whether host-layout is configured.
func CheckHelperTrust(trust string, layoutSet bool) error {
	switch trust {
	case "", HelperTrustNormal:
		return nil
	case HelperTrustLow:
		if !layoutSet {
			return errors.New("helper-trust = low requires host-layout (us or jp): the layout that the helper reports is not used")
		}
		return nil
	}
	return fmt.Errorf("helper-trust must be normal or low (given: %q)", trust)
}

func (s *Server) lowTrust() bool { return s.cfg.HelperTrust == HelperTrustLow }

// Records of what the helper reports: 60 at once and one more each second.
const (
	helperLogRate  = 1
	helperLogBurst = 60
)

// logHelper logs something the helper reported, unless there is too much of it. The next record says how many are
// missing.
func (s *Server) logHelper(level slog.Level, msg string, args ...any) {
	if s.helperLog != nil && !s.helperLog.Allow() {
		s.helperLogMissing.Add(1)
		return
	}
	if n := s.helperLogMissing.Swap(0); n > 0 {
		args = append(args, "records_left_out_before", n)
	}
	s.log.Log(context.Background(), level, msg, args...)
}

// clipAnnounceEvery is how often the client hears of a new copy on the host. Of several within that time, only the
// last one counts: the client fetches what is on the host's clipboard at that moment.
const clipAnnounceEvery = 250 * time.Millisecond

// clipAnnouncer passes clip_available on, at most once per clipAnnounceEvery.
type clipAnnouncer struct {
	mu      sync.Mutex
	last    time.Time
	timer   *time.Timer // set while pending waits
	pending ipc.Message
}

// pass calls send with m, now or later (then in a goroutine of its own, and only with the newest m).
func (a *clipAnnouncer) pass(m ipc.Message, send func(ipc.Message)) {
	a.mu.Lock()
	if a.timer != nil {
		a.pending = m
		a.mu.Unlock()
		return
	}
	wait := clipAnnounceEvery - time.Since(a.last)
	if a.last.IsZero() || wait <= 0 {
		a.last = time.Now()
		a.mu.Unlock()
		send(m)
		return
	}
	a.pending = m
	a.timer = time.AfterFunc(wait, func() {
		a.mu.Lock()
		m := a.pending
		a.pending, a.timer, a.last = nil, nil, time.Now()
		a.mu.Unlock()
		if m != nil {
			send(m)
		}
	})
	a.mu.Unlock()
}

// drop forgets what waits (the helper is gone).
func (a *clipAnnouncer) drop() {
	a.mu.Lock()
	a.pending = nil
	a.mu.Unlock()
}
