// Package ratelimit はセッションごとの入力レート制限（トークンバケット）を提供する。
package ratelimit

import (
	"sync"
	"time"
)

// Bucket はトークンバケット。rate 個/秒で補充され、最大 burst 個までためられる。
// 1 メッセージにつき 1 トークンを使い、足りなければ破棄して数える。
type Bucket struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	tokens  float64
	last    time.Time
	dropped uint64
	now     func() time.Time
}

// New は満杯の状態から始まるバケットを作る。burst が 0 以下なら rate と同じ（1 秒分）にする。
func New(rate, burst float64) *Bucket {
	if burst <= 0 {
		burst = rate
	}
	return &Bucket{rate: rate, burst: burst, tokens: burst, now: time.Now}
}

// WithClock は時計を差し替える（試験用。補充が実際の時間の経過に左右されないようにする）。b を返す。
func (b *Bucket) WithClock(now func() time.Time) *Bucket {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = now
	return b
}

// Allow はトークンを 1 つ使えれば true を返す。使えなければ破棄数を増やして false を返す。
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

// Dropped はこれまでに破棄した数を返す。
func (b *Bucket) Dropped() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dropped
}
