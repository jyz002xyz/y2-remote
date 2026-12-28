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
	os        string // the host's, as the gesture settings name it
	mock      *mockLog
	interrupt func(up, down bool, before, during, noticed func() error) (time.Time, error)
	answered  func() error
	works     func(name string, back time.Time) error
	blind     func(on bool) error
	key       func(typ, code, key string, vk int) error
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
		time.Sleep(300 * time.Millisecond)
		before := strings.Count(in.mock.since(), "MOTION")
		if err := touchEvent(ctx, cdp, "touchMove", [2]float64{p[0] + 60, p[1]}); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
			return err
		}
		time.Sleep(500 * time.Millisecond)
		if s := in.mock.since(); regexp.MustCompile(`BUTTON|WHEEL|KEY `).MatchString(s) || strings.Count(s, "MOTION") != before {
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
	if err := setGestureFor(ctx, cdp, lines, in.os, "tap3", "next_desktop"); err != nil {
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
	if s := in.mock.since(); strings.Contains(s, "MetaLeft") {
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
	return soonLine(ctx, lines, `^SELFTEST gestures save `+in.os+` 200$`)
}

// runInterruptWindows is the run with a Windows host whose focused field takes a password (-interrupt-windows): the
// shortcuts that the gestures send there, then text typed while the connection is interrupted, then the gestures above.
func runInterruptWindows(ctx context.Context, cdp *client, lines <-chan string, in interruption) error {
	for _, c := range []struct {
		action string
		keys   []string
	}{
		{"prev_desktop", []string{"MetaLeft", "ControlLeft", "ArrowLeft"}},
		{"next_desktop", []string{"MetaLeft", "ControlLeft", "ArrowRight"}},
		{"overview", []string{"MetaLeft", "Tab"}},
	} {
		if err := setGestureFor(ctx, cdp, lines, in.os, "tap3", c.action); err != nil {
			return err
		}
		var pts [][2]float64
		for _, nx := range []float64{0.3, 0.5, 0.4} {
			x, y, err := videoPoint(ctx, cdp, nx, 0.7)
			if err != nil {
				return err
			}
			pts = append(pts, [2]float64{x, y})
		}
		re := ""
		for _, k := range c.keys {
			re += `KEY ` + k + ` down.*\n(.*\n)*`
		}
		for i := len(c.keys) - 1; i >= 0; i-- {
			re += `KEY ` + c.keys[i] + ` up.*\n(.*\n)*`
		}
		if err := fingerTap(ctx, cdp, lines, in.mock, pts, re); err != nil {
			return fmt.Errorf("[gestures] Windows, %s: %w", c.action, err)
		}
		if n := strings.Count(in.mock.since(), "KEY "); n != 2*len(c.keys) {
			return fmt.Errorf("[gestures] Windows, %s: %d key events, want %d:\n%s", c.action, n, 2*len(c.keys), in.mock.since())
		}
		fmt.Printf("  ✔ [gestures] Windows, %s: %s, released in reverse\n", c.action, strings.Join(c.keys, " "))
	}

	// The mock refuses text that is not ASCII in a password field, so its refusal tells that text reached it
	text := func(s string) error {
		_, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": s})
		return err
	}
	password := func(scene string) error { // the mock's -password-key; it shows no keys in a password field
		if err := errors.Join(in.key("rawKeyDown", "F22", "F22", 133), in.key("keyUp", "F22", "F22", 133)); err != nil {
			return err
		}
		return in.mock.wait(ctx, `INPUT_SCENE `+scene, 5*time.Second)
	}
	const name = "a password field: text typed meanwhile did not arrive"
	back, err := in.interrupt(true, true, func() error { return password("password") }, func() error {
		if err := clickVideo(ctx, cdp, 0.5, 0.5); err != nil {
			return err
		}
		return text("古い")
	}, nil)
	if err != nil {
		return err
	}
	if err := in.answered(); err != nil {
		return err
	}
	if err := errors.Join(clickVideo(ctx, cdp, 0.5, 0.5), text("新しい")); err != nil {
		return err
	}
	if err := in.mock.wait(ctx, `SECURE_INPUT_REFUSED`, 5*time.Second); err != nil {
		return fmt.Errorf("[interrupted] text after it, in a password field: %w", err)
	}
	if err := password("normal"); err != nil {
		return err
	}
	if n := strings.Count(in.mock.since(), "SECURE_INPUT_REFUSED"); n != 1 {
		return fmt.Errorf("[interrupted] %s: %d texts arrived, want only the one typed afterwards:\n%s", name, n, in.mock.since())
	}
	if err := in.works(name+", and what was typed afterwards did", back); err != nil {
		return err
	}
	return runInterruptTouch(ctx, cdp, lines, in)
}

// multiTapMax is MULTI_TAP_MS of web/touch.js: fingers that stay longer are no tap for the page.
const multiTapMax = 400 * time.Millisecond

// fingerTap taps with several fingers and waits until the helper got what re says. On a busy machine this program can take
// too long between touching and lifting. Only then does it tap again: a tap that was fast enough has to work.
func fingerTap(ctx context.Context, cdp *client, lines <-chan string, mock *mockLog, pts [][2]float64, re string) error {
	for try := 1; ; try++ {
		mock.mark()
		start := time.Now()
		if err := touchEvent(ctx, cdp, "touchStart", pts...); err != nil {
			return err
		}
		time.Sleep(70 * time.Millisecond)
		if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
			return err
		}
		took := time.Since(start) // at least as long as the page sees it
		err := mock.wait(ctx, re, 5*time.Second)
		if err == nil {
			return nil
		}
		for more := true; more; { // what the page said, which nothing has printed yet
			select {
			case l := <-lines:
				fmt.Println(l)
			default:
				more = false
			}
		}
		took = took.Round(time.Millisecond)
		if took <= multiTapMax || try == 3 {
			return fmt.Errorf("a tap of %v (try %d): %w", took, try, err)
		}
		fmt.Printf("  the fingers stayed for %v, too long for a tap: once more\n", took)
	}
}

func soonLine(ctx context.Context, lines <-chan string, re string) error {
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return expect(c, lines, []check{{"[interrupted] " + strings.Trim(re, "^$"), regexp.MustCompile(re)}})
}
