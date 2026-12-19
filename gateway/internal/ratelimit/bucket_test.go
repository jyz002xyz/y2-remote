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
			t.Fatalf("%d 個目が拒否されました（バースト 100 のはず）", i+1)
		}
	}
	for range 5 {
		if b.Allow() {
			t.Fatal("バーストを超えた分は破棄されるはず")
		}
	}
	if b.Dropped() != 5 {
		t.Fatalf("破棄数 %d、5 のはず", b.Dropped())
	}
}

func TestRefill(t *testing.T) {
	b := New(240, 0)
	now := fakeClock(b)
	for b.Allow() {
	}
	*now = now.Add(100 * time.Millisecond) // 24 個分
	n := 0
	for b.Allow() {
		n++
	}
	if n != 24 {
		t.Fatalf("100ms で 24 個補充されるはずが %d 個", n)
	}
	// 長時間空いても burst を超えない
	*now = now.Add(time.Hour)
	n = 0
	for b.Allow() {
		n++
	}
	if n != 240 {
		t.Fatalf("上限は burst（240）のはずが %d", n)
	}
}

// 持続的な送信は rate に収まる
func TestSustainedRate(t *testing.T) {
	b := New(100, 0)
	now := fakeClock(b)
	ok := 0
	for range 2000 { // 1ms ごと 2 秒間 = 2000 回
		*now = now.Add(time.Millisecond)
		if b.Allow() {
			ok++
		}
	}
	// 最初のバースト 100 + 2 秒 × 100
	if ok < 295 || ok > 301 {
		t.Fatalf("通過数 %d、約 300 のはず", ok)
	}
}
