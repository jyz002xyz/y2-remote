package main

// Touch gestures that begin, go on or end while the connection is interrupted (added 2026-12-26; part of -interrupt).
// What a gesture sent meanwhile is old, like keys. A finger that is still down when the connection is back does nothing
// more until it is lifted, because everything was released; zooming is the page's own and goes on working.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// interruption is what runInterrupt lends to the checks: interrupt cuts the connection until the gateway has noticed
// (up: page to gateway, down: gateway to page), answered waits for the page's answer, works checks that keys arrive.
type interruption struct {
	mock      *mockLog
	interrupt func(up, down bool, before, during, noticed func() error) (time.Time, error)
	answered  func() error
	works     func(name string, back time.Time) error
	blind     func(on bool) error
}

func runInterruptTouch(ctx context.Context, cdp *client, lines <-chan string, in interruption) error {
	var perr error
	pt := func(nx, ny float64) [2]float64 {
		x, y, err := videoPoint(ctx, cdp, nx, ny)
		perr = errors.Join(perr, err)
		return [2]float64{x, y}
	}
	// lift moves the finger that is still down and lifts it: neither may do anything, nor what was sent before
	lift := func(name string, p [2]float64) error {
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{p[0] + 60, p[1]}); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
		if s := in.mock.since(); regexp.MustCompile(`BUTTON|WHEEL|KEY `).MatchString(s) {
			return fmt.Errorf("[interrupted] %s: the helper got:\n%s", name, s)
		}
		return nil
	}
	// tap checks that a new tap clicks at that place of the video
	tap := func(name string, nx, ny float64) error {
		p := pt(nx, ny)
		if perr != nil {
			return perr
		}
		if err := tapAt(ctx, cdp, p[0], p[1]); err != nil {
			return err
		}
		at := fmt.Sprintf(`x=%.2f\d y=%.2f\d`, nx, ny)
		if err := in.mock.wait(ctx, `BUTTON #\d+ `+at+` buttons=\[left\]\n(.*\n)*BUTTON #\d+ `+at+` buttons=\[\]`, 5*time.Second); err != nil {
			return fmt.Errorf("[interrupted] %s: %w", name, err)
		}
		return nil
	}

	// 1. Only the gateway notices: a three-finger tap set to a shortcut, then a long press whose finger stays down
	if err := setGesture(ctx, cdp, lines, "tap3", "next_desktop"); err != nil {
		return err
	}
	if err := in.blind(true); err != nil {
		return err
	}
	p := pt(0.5, 0.5)
	name := "only the gateway noticed: the shortcut of a three-finger tap and a long press did not arrive"
	back, err := in.interrupt(true, false, nil, func() error {
		if err := gesture(ctx, cdp, [][2]float64{pt(0.3, 0.7), pt(0.5, 0.7), pt(0.4, 0.7)}, 0, 0, 1, 1); err != nil {
			return err
		}
		if err := soonLine(ctx, lines, `^SELFTEST gesture next_desktop$`); err != nil {
			return err
		}
		if err := touchEvent(ctx, cdp, "touchStart", p); err != nil {
			return err
		}
		time.Sleep(700 * time.Millisecond)
		return nil
	}, nil)
	if err := errors.Join(err, perr); err != nil {
		return err
	}
	if err := in.answered(); err != nil {
		return err
	}
	if err := lift(name, p); err != nil {
		return err
	}
	if err := tap(name, 0.4, 0.3); err != nil {
		return err
	}
	if err := in.works(name, back); err != nil {
		return err
	}
	if s := in.mock.since(); strings.Contains(s, "PageDown") || strings.Contains(s, "MetaLeft") {
		return fmt.Errorf("[interrupted] %s: the helper got:\n%s", name, s)
	}

	// 2. The page notices too: a drag that began before and goes on afterwards
	if err := in.blind(false); err != nil {
		return err
	}
	name = "a drag through the interruption ended with it"
	back, err = in.interrupt(true, true, func() error {
		if err := touchEvent(ctx, cdp, "touchStart", p); err != nil {
			return err
		}
		time.Sleep(50 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{p[0] + 30, p[1]}); err != nil {
			return err
		}
		return in.mock.wait(ctx, `BUTTON .*buttons=[^\n]*(?i:left)`, 5*time.Second)
	}, func() error {
		return touchEvent(ctx, cdp, "touchMove", [2]float64{p[0] + 45, p[1]})
	}, nil)
	if err != nil {
		return err
	}
	if err := in.answered(); err != nil {
		return err
	}
	if err := lift(name, p); err != nil {
		return err
	}
	if err := tap(name, 0.6, 0.3); err != nil {
		return err
	}
	if err := in.works(name, back); err != nil {
		return err
	}

	// 3. Zooming while the page knows that there is no connection
	name = "zooming meanwhile worked, and a tap afterwards clicked where it was seen"
	back, err = in.interrupt(true, true, nil, func() error { return nil }, func() error {
		time.Sleep(300 * time.Millisecond)
		return gesture(ctx, cdp, [][2]float64{pt(0.45, 0.5), pt(0.55, 0.5)}, 0, 0, 2, 10)
	})
	if err := errors.Join(err, perr); err != nil {
		return err
	}
	if err := in.answered(); err != nil {
		return err
	}
	if z, err := evaluate(ctx, cdp, `String(new DOMMatrix(getComputedStyle(document.getElementById('video')).transform).a)`); err != nil {
		return err
	} else if !regexp.MustCompile(`^(1\.[5-9]|2)`).MatchString(z) {
		return fmt.Errorf("[interrupted] the pinch zoomed to %s, want about 2", z)
	}
	if err := tap(name, 0.55, 0.45); err != nil {
		return err
	}
	if err := in.works(name, back); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `(document.getElementById('zoom-reset').click(), document.getElementById('gest-reset').click(), 'ok')`); err != nil {
		return err
	}
	return soonLine(ctx, lines, `^SELFTEST gestures save linux 200$`)
}

func soonLine(ctx context.Context, lines <-chan string, re string) error {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return expect(c, lines, []check{{"[interrupted] " + strings.Trim(re, "^$"), regexp.MustCompile(re)}})
}
