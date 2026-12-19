package server

import (
	"testing"
	"time"
)

func TestIdleWatch(t *testing.T) {
	w := &idleWatch{timeout: 30 * time.Minute, warn: time.Minute}
	t0 := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	last := t0
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	steps := []struct {
		now     time.Duration
		last    time.Duration // 最後の入力（t0 からの時間）
		want    idleAction
		remainS int
	}{
		{10 * time.Minute, 0, idleNone, 0},
		{29*time.Minute - time.Second, 0, idleNone, 0},
		{29 * time.Minute, 0, idleWarn, 60},                                              // 1 分前に予告
		{29*time.Minute + 10*time.Second, 0, idleNone, 0},                                // 予告は 1 回だけ
		{29*time.Minute + 20*time.Second, 29*time.Minute + 15*time.Second, idleClear, 0}, // 予告の間の入力で取り消し
		{30 * time.Minute, 29*time.Minute + 15*time.Second, idleNone, 0},                 // 時間は入力から数え直す
		{58*time.Minute + 15*time.Second, 29*time.Minute + 15*time.Second, idleWarn, 60},
		{59*time.Minute + 15*time.Second, 29*time.Minute + 15*time.Second, idleExpire, 0},
	}
	for i, s := range steps {
		last = at(s.last)
		act, rem := w.step(at(s.now), last)
		if act != s.want {
			t.Fatalf("%d（%v）: act=%d、%d のはず", i, s.now, act, s.want)
		}
		if s.want == idleWarn {
			if got := idleWarningMsg(rem, w.timeout)["remaining_s"]; got != s.remainS {
				t.Fatalf("%d: remaining_s=%v、%d のはず", i, got, s.remainS)
			}
		}
	}
}

func TestIdleWatchDisabled(t *testing.T) {
	w := &idleWatch{}
	if act, _ := w.step(time.Now(), time.Now().Add(-100*time.Hour)); act != idleNone {
		t.Fatalf("無効（0）なのに act=%d", act)
	}
}

func TestValidateIdle(t *testing.T) {
	ok := [][2]time.Duration{{0, 0}, {0, time.Hour}, {DefaultIdleTimeout, DefaultIdleWarn}, {10 * time.Second, 5 * time.Second}}
	for _, c := range ok {
		if err := ValidateIdle(c[0], c[1]); err != nil {
			t.Errorf("%v: %v", c, err)
		}
	}
	bad := [][2]time.Duration{{time.Second, 0}, {time.Minute, time.Minute}, {time.Minute, 2 * time.Minute}, {time.Minute, 0}, {-time.Minute, time.Second}}
	for _, c := range bad {
		if err := ValidateIdle(c[0], c[1]); err == nil {
			t.Errorf("%v: 拒否されるはず", c)
		}
	}
	if got := idleMinutes(30 * time.Minute); got != "30 分" {
		t.Errorf("idleMinutes(30m)=%q", got)
	}
	if got := idleMinutes(12 * time.Second); got != "12 秒" {
		t.Errorf("idleMinutes(12s)=%q", got)
	}
}

func TestEffectiveIdle(t *testing.T) {
	cases := []struct {
		timeout, warn         time.Duration
		wantTimeout, wantWarn time.Duration
		ok                    bool
	}{
		{DefaultIdleTimeout, DefaultIdleWarn, 30 * time.Minute, time.Minute, true},
		{2 * time.Minute, time.Minute, 2 * time.Minute, time.Minute, true},
		{2 * time.Minute, 5 * time.Minute, 2 * time.Minute, time.Minute, true}, // 予告は半分まで
		{10 * time.Second, 4 * time.Second, 10 * time.Second, 4 * time.Second, true},
		{0, time.Minute, 0, 0, true},                // 無効
		{0, -time.Minute, 0, 0, true},               // 無効なら予告は見ない
		{3 * time.Second, time.Second, 0, 0, false}, // 最小より短い
		{-time.Minute, time.Second, 0, 0, false},
		{time.Minute, 0, 0, 0, false},
		{time.Minute, -time.Second, 0, 0, false},
	}
	for _, c := range cases {
		gt, gw, err := EffectiveIdle(c.timeout, c.warn)
		if (err == nil) != c.ok {
			t.Errorf("%v/%v: err=%v", c.timeout, c.warn, err)
			continue
		}
		if c.ok && (gt != c.wantTimeout || gw != c.wantWarn) {
			t.Errorf("%v/%v: %v/%v、%v/%v のはず", c.timeout, c.warn, gt, gw, c.wantTimeout, c.wantWarn)
		}
	}
	if got := DescribeIdle(0, 0); got != "無効（切らない）" {
		t.Errorf("DescribeIdle(0)=%q", got)
	}
}
