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
		last    time.Duration // last input (time since t0)
		want    idleAction
		remainS int
	}{
		{10 * time.Minute, 0, idleNone, 0},
		{29*time.Minute - time.Second, 0, idleNone, 0},
		{29 * time.Minute, 0, idleWarn, 60},                                              // warn 1 minute before
		{29*time.Minute + 10*time.Second, 0, idleNone, 0},                                // warn only once
		{29*time.Minute + 20*time.Second, 29*time.Minute + 15*time.Second, idleClear, 0}, // input during the warning withdraws it
		{30 * time.Minute, 29*time.Minute + 15*time.Second, idleNone, 0},                 // the timer restarts from the input
		{58*time.Minute + 15*time.Second, 29*time.Minute + 15*time.Second, idleWarn, 60},
		{59*time.Minute + 15*time.Second, 29*time.Minute + 15*time.Second, idleExpire, 0},
	}
	for i, s := range steps {
		last = at(s.last)
		act, rem := w.step(at(s.now), last)
		if act != s.want {
			t.Fatalf("%d (%v): act=%d, want %d", i, s.now, act, s.want)
		}
		if s.want == idleWarn {
			if got := idleWarningMsg(rem, w.timeout)["remaining_s"]; got != s.remainS {
				t.Fatalf("%d: remaining_s=%v, want %d", i, got, s.remainS)
			}
		}
	}
}

func TestIdleWatchDisabled(t *testing.T) {
	w := &idleWatch{}
	if act, _ := w.step(time.Now(), time.Now().Add(-100*time.Hour)); act != idleNone {
		t.Fatalf("act=%d even though disabled (0)", act)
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
			t.Errorf("%v: should be rejected", c)
		}
	}
	if got := idleMinutes(30 * time.Minute); got != "30 minutes" {
		t.Errorf("idleMinutes(30m)=%q", got)
	}
	if got := idleMinutes(time.Minute); got != "1 minute" {
		t.Errorf("idleMinutes(1m)=%q", got)
	}
	if got := idleMinutes(12 * time.Second); got != "12 seconds" {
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
		{2 * time.Minute, 5 * time.Minute, 2 * time.Minute, time.Minute, true}, // warning is capped at half
		{10 * time.Second, 4 * time.Second, 10 * time.Second, 4 * time.Second, true},
		{0, time.Minute, 0, 0, true},                // disabled
		{0, -time.Minute, 0, 0, true},               // when disabled, warn is not checked
		{3 * time.Second, time.Second, 0, 0, false}, // shorter than the minimum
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
			t.Errorf("%v/%v: got %v/%v, want %v/%v", c.timeout, c.warn, gt, gw, c.wantTimeout, c.wantWarn)
		}
	}
	if got := DescribeIdle(0, 0); got != "disabled (never disconnect)" {
		t.Errorf("DescribeIdle(0)=%q", got)
	}
}
