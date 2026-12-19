package auth

import (
	"net"
	"sync"
	"time"
)

// Failure limits
const (
	MaxFailures   = 5                // after this many failures,
	LockoutPeriod = 5 * time.Minute  // login and enrollment are refused for this long
	FailureWindow = 15 * time.Minute // the count restarts once this much time has passed since the last failure
)

// GlobalKey is the key of the shared counter used when sources cannot be told apart.
const GlobalKey = "global"

// SourceKey returns the unit by which failures are counted.
// Loopback connections (relayed by tailscale serve, or a local browser) cannot be told apart by source, so
// headers added by serve (such as Tailscale-User-Login) are not trusted and all such attempts share one counter.
func SourceKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return GlobalKey
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() {
		return GlobalKey
	}
	return ip.String()
}

type failState struct {
	fails int
	last  time.Time
	until time.Time
}

// Limiter limits failures per source.
type Limiter struct {
	mu  sync.Mutex
	m   map[string]*failState
	now func() time.Time
}

// NewLimiter creates an empty limiter.
func NewLimiter() *Limiter { return &Limiter{m: map[string]*failState{}, now: time.Now} }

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

// Success clears the failure count on success (an active lockout deadline is kept).
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.m[key]; st != nil {
		st.fails = 0
	}
}
