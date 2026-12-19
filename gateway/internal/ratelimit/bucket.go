// Package ratelimit provides per-session input rate limiting (token bucket).
package ratelimit

import (
	"sync"
	"time"
)

// Bucket is a token bucket. It refills at rate tokens per second and holds at most burst tokens.
// Each message uses one token; when there are not enough, the message is dropped and counted.
type Bucket struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	tokens  float64
	last    time.Time
	dropped uint64
	now     func() time.Time
}

// New creates a bucket that starts full. If burst is 0 or less, it is set equal to rate (one second's worth).
func New(rate, burst float64) *Bucket {
	if burst <= 0 {
		burst = rate
	}
	return &Bucket{rate: rate, burst: burst, tokens: burst, now: time.Now}
}

// WithClock replaces the clock (for tests, so refilling does not depend on real elapsed time). It returns b.
func (b *Bucket) WithClock(now func() time.Time) *Bucket {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = now
	return b
}

// Allow returns true if one token could be used. Otherwise it increments the drop count and returns false.
func (b *Bucket) Allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
	}
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true
	}
	b.dropped++
	return false
}

// Dropped returns the number of messages dropped so far.
func (b *Bucket) Dropped() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}
