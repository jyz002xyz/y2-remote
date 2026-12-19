package ratelimit

import (
	"testing"
	"time"
)

func fakeClock(b *Bucket) *time.Time {
	t := time.Unix(1000, 0)
	b.now = func() time.Time { return t }
	return &t
}

func TestBurstThenDrop(t *testing.T) {
	b := New(100, 0)
	fakeClock(b)
	for i := range 100 {
		if !b.Allow() {
			t.Fatalf("message %d was rejected (burst should be 100)", i+1)
		}
	}
	for range 5 {
		if b.Allow() {
			t.Fatal("messages beyond the burst should be dropped")
		}
	}
	if b.Dropped() != 5 {
		t.Fatalf("dropped count %d, want 5", b.Dropped())
	}
}

func TestRefill(t *testing.T) {
	b := New(240, 0)
	now := fakeClock(b)
	for b.Allow() {
	}
	*now = now.Add(100 * time.Millisecond) // 24 tokens' worth
	n := 0
	for b.Allow() {
		n++
	}
	if n != 24 {
		t.Fatalf("100ms should refill 24 tokens, got %d", n)
	}
	// Even after a long idle period, tokens do not exceed burst
	*now = now.Add(time.Hour)
	n = 0
	for b.Allow() {
		n++
	}
	if n != 240 {
		t.Fatalf("the cap should be burst (240), got %d", n)
	}
}

// Sustained sending stays within rate
func TestSustainedRate(t *testing.T) {
	b := New(100, 0)
	now := fakeClock(b)
	ok := 0
	for range 2000 { // every 1ms for 2 seconds = 2000 calls
		*now = now.Add(time.Millisecond)
		if b.Allow() {
			ok++
		}
	}
	// Initial burst of 100 + 2 seconds x 100
	if ok < 295 || ok > 301 {
		t.Fatalf("passed %d, want about 300", ok)
	}
}
