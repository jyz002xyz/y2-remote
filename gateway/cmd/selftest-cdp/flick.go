package main

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"time"
)

// The 12-key (flick) layout of the Japanese input (J2, added 2026-12-23; web/flick.js). Checked in the notebook
// layout: the 12 key (shown only while the Japanese input is on) switches to four rows of kana keys in the height of
// the QWERTY keys; flicks type kana into the reading (the guide over the key shows the kana the finger points to):
// に (な left), ほ (は down), ん (わ up), こ (か down) and ゛ make にほんご, 日本語 is the first candidate and Enter sends
// it as TEXT; Backspace takes back the ゛, Space selects the next candidate, Esc drops the reading without sending
// anything; a password field on the host brings the QWERTY keys back and drops the reading; ABC goes back to QWERTY.
// flickSizeCheck checks, at each size of the notebook layout, that the 12 keys fit (no scrolling, the keyboard's
// height unchanged) and are large enough to press.

const flickMinKey = 40 // px: the smallest kana key accepted (width and height)

var flickDirOffset = map[string][2]float64{"c": {0, 0}, "l": {-1, 0}, "u": {0, -1}, "r": {1, 0}, "d": {0, 1}}

// flickPadKey touches a key of the own keyboard, moves 36 px in the direction (c: none) and lifts the finger. With
// check, the guide is read while the finger is still on the key.
func flickPadKey(ctx context.Context, cdp *client, id, dir string, check func() error) error {
	x, y, err := padKeyPoint(ctx, cdp, id)
	if err != nil {
		return err
	}
	touch := func(typ string, px, py float64) error {
		pts := []map[string]any{{"x": px, "y": py, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
		_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": pts})
		return err
	}
	if err := touch("touchStart", x, y); err != nil {
		return err
	}
	o := flickDirOffset[dir]
	for _, f := range []float64{12, 24, 36} {
		time.Sleep(15 * time.Millisecond)
		if err := touch("touchMove", x+o[0]*f, y+o[1]*f); err != nil {
			return err
		}
	}
	time.Sleep(40 * time.Millisecond)
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	time.Sleep(120 * time.Millisecond)
	return nil
}

func flickSizeCheck(ctx context.Context, cdp *client, name string) error {
	before, err := jaStateNow(ctx, cdp)
	if err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestJaSet(true, true)`); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	s, err := jaStateNow(ctx, cdp)
	if err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestJaSet(false, false)`); err != nil {
		return err
	}
	if s.Mode != "flick" || s.FlickRows != 4 || s.KanaKeys != 11 {
		return fmt.Errorf("[flick] %s: the 12-key layout is not drawn (mode %s, %d rows, %d kana keys)", name, s.Mode, s.FlickRows, s.KanaKeys)
	}
	if s.Scrolled || s.KbdBottom > s.InnerH+0.5 || math.Abs(s.KbdH-before.KbdH) > 1 {
		return fmt.Errorf("[flick] %s: scrolled %v, keyboard %.0f px high (QWERTY %.0f), bottom %.0f of %.0f", name, s.Scrolled, s.KbdH, before.KbdH, s.KbdBottom, s.InnerH)
	}
	if s.KanaMinW < flickMinKey || s.KanaMinH < flickMinKey {
		return fmt.Errorf("[flick] %s: the kana keys are %.0fx%.0f px at the smallest (want %d px or more)", name, s.KanaMinW, s.KanaMinH, flickMinKey)
	}
	fmt.Printf("  ✔ [flick] %s: the 12 keys fit in the keyboard's %.0f px without scrolling; the kana keys are at least %.0fx%.0f px\n",
		name, s.KbdH, s.KanaMinW, s.KanaMinH)
	return nil
}

func notebookFlick(ctx context.Context, cdp *client, lines <-chan string) error {
	drainLines(ctx, lines, 200*time.Millisecond)
	// 1. The 12 key appears with the Japanese input on, and switches to the 12-key layout
	if _, _, err := padKeyPoint(ctx, cdp, "layout"); err == nil {
		return fmt.Errorf("[flick] the 12 key is shown with the Japanese input off")
	}
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[flick] the Japanese input is on", regexp.MustCompile(`^SELFTEST ja on=true stop=none$`)}}); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "layout"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[flick] the 12 key switched to the 12-key layout", regexp.MustCompile(`^SELFTEST ja layout=flick$`)}}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] four rows of kana keys are drawn", func(s jaState) bool { return s.Mode == "flick" && s.FlickRows == 4 && !s.Scrolled }); err != nil {
		return err
	}

	// 2. にほんご by flicks (the guide shows the kana the finger points to); 日本語 first; Enter sends it as TEXT
	type stroke struct{ id, dir, guide string }
	for _, k := range []stroke{{"f-na", "l", "に"}, {"f-ha", "d", "ほ"}, {"f-wa", "u", "ん"}, {"f-ka", "d", "こ"}} {
		k := k
		if err := flickPadKey(ctx, cdp, k.id, k.dir, func() error {
			s, err := jaStateNow(ctx, cdp)
			if err != nil {
				return err
			}
			if s.Guide != k.guide {
				return fmt.Errorf("[flick] the guide over %s shows %q while flicking %s, want %q", k.id, s.Guide, k.dir, k.guide)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	fmt.Println("  ✔ [flick] the guide over the key showed the kana of each direction")
	if err := tapPadKey(ctx, cdp, "f-mod"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] な←, は↓, わ↑, か↓ and ゛: にほんご, 日本語 first", func(s jaState) bool {
		return s.Reading == "にほんご" && s.Fresh && len(s.Cands) > 1 && s.Cands[0] == "日本語"
	}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[flick] nothing was sent while composing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "f-Enter"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[flick] Enter sent 日本語 as TEXT", textEcho("日本語")}}); err != nil {
		return err
	}

	// 3. Backspace takes back the ゛; Space selects the next candidate; Esc drops the reading
	for _, k := range []stroke{{"f-na", "l", ""}, {"f-ha", "d", ""}, {"f-wa", "u", ""}, {"f-ka", "d", ""}} {
		if err := flickPadKey(ctx, cdp, k.id, k.dir, nil); err != nil {
			return err
		}
	}
	if err := tapPadKey(ctx, cdp, "f-mod"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] にほんご again", func(s jaState) bool { return s.Reading == "にほんご" }); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "f-Backspace"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] Backspace took back the ゛: にほんこ", func(s jaState) bool { return s.Reading == "にほんこ" }); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] candidates for にほんこ", func(s jaState) bool { return s.Fresh && len(s.Cands) > 1 }); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "f-Space"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] Space selected the second candidate", func(s jaState) bool { return s.Sel == 1 }); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "f-Escape"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] Esc dropped the reading", func(s jaState) bool { return s.ReadingLen == 0 }); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[flick] Backspace, Space and Esc sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}

	// 4. A password field on the host: the QWERTY keys are back and the reading is dropped; after it, the 12 keys
	if err := flickPadKey(ctx, cdp, "f-a", "c", nil); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] あ typed", func(s jaState) bool { return s.Reading == "あ" }); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), 'ok'`); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] a password field: the QWERTY keys are back and the reading dropped", func(s jaState) bool {
		return s.Stop == "scene" && s.Mode == "qwerty-ja" && s.FlickRows == 0 && s.ReadingLen == 0
	}); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] after it the 12 keys are back", func(s jaState) bool { return s.Mode == "flick" && s.FlickRows == 4 }); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[flick] nothing was sent for the password field", regexp.MustCompile(`^SELFTEST echo TEXT `), 300*time.Millisecond); err != nil {
		return err
	}

	// 5. ABC: back to the QWERTY keys; the Japanese input off
	if err := tapPadKey(ctx, cdp, "layout"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[flick] ABC switched back to the QWERTY keys", regexp.MustCompile(`^SELFTEST ja layout=qwerty$`)}}); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[flick] the Japanese input is off", regexp.MustCompile(`^SELFTEST ja on=false `)}}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[flick] QWERTY without the 12 key", func(s jaState) bool { return s.Mode == "qwerty" && s.FlickRows == 0 }); err != nil {
		return err
	}
	if _, _, err := padKeyPoint(ctx, cdp, "layout"); err == nil {
		return fmt.Errorf("[flick] the 12 key is still shown with the Japanese input off")
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
