package auth

import (
	"net/netip"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
)

// Failure limits
const (
	MaxFailures   = 5                // after this many failures,
	LockoutPeriod = 5 * time.Minute  // login and enrollment are refused for this long
	FailureWindow = 15 * time.Minute // the count restarts once this much time has passed since the last failure
	maxSources    = 1024             // sources counted separately at the same time
)

// GlobalKey is the key of the shared counter used when sources cannot be told apart.
const GlobalKey = "global"

// OtherKey is the key of the counter shared by the sources that come after maxSources others.
const OtherKey = "other"

// SourceKey returns the unit by which failures are counted (netutil.Source).
// Loopback connections (relayed by tailscale serve, or a local browser) cannot be told apart by source, so
// headers added by serve (such as Tailscale-User-Login) are not trusted and all such attempts share one counter.
func SourceKey(remoteAddr string, vpn netip.Prefix) string {
	if s := netutil.Source(remoteAddr, vpn); s != "" && s != netutil.LoopbackSource {
		return s
	}
	return GlobalKey
}

type failState struct {
	fails int
	last  time.Time
	until time.Time

	refused int // failures while locked out, since the last TakeRefused
}

// Limiter limits failures per source.
type Limiter struct {
	mu  sync.Mutex
	m   map[string]*failState
	now func() time.Time
}

// NewLimiter creates an empty limiter.
func NewLimiter() *Limiter { return &Limiter{m: map[string]*failState{}, now: time.Now} }

// Key returns the key under which a failure of the source key is counted: key itself, or OtherKey while maxSources
// other sources are being counted. Sources whose failures no longer matter are forgotten first.
func (l *Limiter) Key(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.m[key] != nil {
		return key
	}
	now := l.now()
	if len(l.m) >= maxSources {
		for k, st := range l.m {
			if now.Sub(st.last) > FailureWindow && !now.Before(st.until) && st.refused == 0 {
				delete(l.m, k)
			}
		}
		if len(l.m) >= maxSources {
			key = OtherKey
		}
	}
	if l.m[key] == nil {
		l.m[key] = &failState{last: now}
	}
	return key
}

// Allowed returns true if key is not locked out. While locked out, it returns the remaining time.
func (l *Limiter) Allowed(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.m[key]
	if st == nil {
		return true, 0
	}
	if now := l.now(); now.Before(st.until) {
		return false, st.until.Sub(now)
	}
	return true, 0
}

// Fail records one failure. It returns true if this failure caused a lockout.
func (l *Limiter) Fail(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	st := l.m[key]
	if st == nil {
		st = &failState{}
		l.m[key] = st
	}
	if now.Sub(st.last) > FailureWindow {
		st.fails = 0
	}
	st.fails++
	st.last = now
	if st.fails >= MaxFailures {
		st.fails = 0
		st.until = now.Add(LockoutPeriod)
		return true
	}
	return false
}

// Refused counts a failure while key is locked out. It does not extend the lockout.
func (l *Limiter) Refused(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.m[key]; st != nil {
		st.refused++
	}
}

// TakeRefused returns the number of failures counted by Refused and starts again from 0.
func (l *Limiter) TakeRefused(key string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.m[key]
	if st == nil {
		return 0
	}
	n := st.refused
	st.refused = 0
	return n
}

// TakeAllRefused is TakeRefused for all sources that have such failures.
func (l *Limiter) TakeAllRefused() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	by := map[string]int{}
	for k, st := range l.m {
		if st.refused > 0 {
			by[k] = st.refused
			st.refused = 0
		}
	}
	return by
}

// Success clears the failure count on success (an active lockout deadline is kept).
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.m[key]; st != nil {
		st.fails = 0
	}
}
