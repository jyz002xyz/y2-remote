package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Swipe typing on the own keyboard (E2, added 2026-12-23; web/swipe.js). Checked in the notebook layout with the
// dictionary of web/dict: a finger drawn over t, h, e sends "the" as keys when it lifts (the path is shown meanwhile)
// and the strip shows other words; the next swipe sends a space first; tapping another word replaces the swiped one;
// after that no second space is sent; learning counts a swiped word that was ended. Not a swipe: a tap, a drag from
// Space, and any drag while a modifier is on, EN is off, the host reports a password field or the Japanese input is on
// (taps that slip and other fingers: web/test/swipe.test.js).

// swipePad draws a finger over keys of the own keyboard. With check, it is called while the finger is still down.
func swipePad(ctx context.Context, cdp *client, check func() error, ids ...string) error {
	return swipePadSteps(ctx, cdp, check, 8, ids...)
}

// swipePadSteps moves the finger in the given number of steps from one key to the next. A step is due 12 ms after the
// one before it was due, not after its reply: the reply comes with the next frame of the page (16.7 ms), and 12 ms more
// left under 5 ms to be in time for the frame after it. Missing it a few times made a drag 100 ms longer.
func swipePadSteps(ctx context.Context, cdp *client, check func() error, steps int, ids ...string) error {
	type pt struct{ x, y float64 }
	var at []pt
	for _, id := range ids {
		x, y, err := padKeyPoint(ctx, cdp, id)
		if err != nil {
			return err
		}
		at = append(at, pt{x, y})
	}
	touch := func(typ string, p pt) error {
		pts := []map[string]any{{"x": p.x, "y": p.y, "radiusX": 5, "radiusY": 5, "force": 1, "id": 1}}
		_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": pts})
		return err
	}
	if err := touch("touchStart", at[0]); err != nil {
		return err
	}
	due := time.Now()
	for i := 1; i < len(at); i++ {
		for k := 1; k <= steps; k++ {
			due = due.Add(12 * time.Millisecond)
			time.Sleep(time.Until(due))
			f := float64(k) / float64(steps)
			if err := touch("touchMove", pt{at[i-1].x + (at[i].x-at[i-1].x)*f, at[i-1].y + (at[i].y-at[i-1].y)*f}); err != nil {
				return err
			}
		}
	}
	time.Sleep(30 * time.Millisecond)
	if check != nil {
		if err := check(); err != nil {
			return err
		}
	}
	if _, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []any{}}); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	return nil
}

// dragSteps is for the drags that must be over before a held key repeats (REPEAT_DELAY_MS in web/softkeys.js).
const dragSteps = 5

func letterKeys(word string) []string {
	var ids []string
	for _, c := range word {
		ids = append(ids, "k-Key"+strings.ToUpper(string(c)))
	}
	return ids
}

func notebookSwipe(ctx context.Context, cdp *client, lines <-chan string) error {
	drainLines(ctx, lines, 200*time.Millisecond)
	down := func(name, code string) check { return check{name, keyEcho(code, "down", "")} }
	js := func(expr string) error { _, err := evaluate(ctx, cdp, expr); return err }

	// 1. t, h, e: "the"
	if err := swipePad(ctx, cdp, func() error {
		s, err := suggestState(ctx, cdp)
		if err == nil && !s.Trace {
			err = fmt.Errorf("[swipe] the path is not shown while the finger is down")
		}
		return err
	}, letterKeys("the")...); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{down(`[swipe] t, h, e: the T key`, "KeyT"), down("[swipe] the H key", "KeyH"), down("[swipe] the E key", "KeyE"),
		{"[swipe] three keys, no space", regexp.MustCompile(`^SELFTEST swipe words=\d+ keys=3 `)}}); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] the strip shows other words", func(s sugState) bool {
		return s.WordLen == 3 && len(s.Shown) >= 1 && len(s.Shown) <= 3 && !s.Trace
	}); err != nil {
		return err
	}

	// 2. The next word: a space first; another word of the strip replaces it
	if err := swipePad(ctx, cdp, nil, letterKeys("world")...); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{down("[swipe] the next swipe sent a space first", "Space"), down("[swipe] then world: W", "KeyW"), down("[swipe] D", "KeyD"),
		{"[swipe] six keys", regexp.MustCompile(`^SELFTEST swipe words=\d+ keys=6 `)}}); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] other words for world", func(s sugState) bool { return s.WordLen == 5 && len(s.Shown) >= 1 }); err != nil {
		return err
	}
	if err := tapSuggestion(ctx, cdp, 0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{down("[swipe] tapping another word took the swiped one back", "Backspace"),
		{"[swipe] five Backspaces and the chosen word", regexp.MustCompile(`^SELFTEST suggest applied backspaces=5 `)}}); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	// (in as few steps as the drags below that are not swipes: from a letter, such a drag is one)
	if err := swipePadSteps(ctx, cdp, nil, dragSteps, letterKeys("the")...); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[swipe] after the chosen word and its space: no second space", regexp.MustCompile(`^SELFTEST swipe words=\d+ keys=3 `)}}); err != nil {
		return err
	}

	// 3. Learning: a swiped word counts when it ends in a sentence (the words before learning was turned on do not)
	if err := js(`document.getElementById('sug-learn').click(), 'ok'`); err != nil {
		return err
	}
	if err := typePad(ctx, cdp, ", "); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] learning on: the ended word was counted", func(s sugState) bool { return s.Learn && s.Learned == 1 }); err != nil {
		return err
	}
	if err := js(`document.getElementById('sug-forget').click(), document.getElementById('sug-learn').click(), 'ok'`); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] forgotten, learning off again", func(s sugState) bool { return !s.Learn && s.Learned == 0 && s.Stored == nil }); err != nil {
		return err
	}

	// 4. Not swipes
	noSwipe := func(name, code, mods string, ids ...string) error {
		// On a busy machine the drag may last longer than REPEAT_DELAY_MS (web/softkeys.js), and Space then rightly
		// repeats: such a try says nothing
		for try := 1; ; try++ {
			drainLines(ctx, lines, 300*time.Millisecond)
			start := time.Now()
			if err := swipePadSteps(ctx, cdp, nil, dragSteps, ids...); err != nil {
				return err
			}
			// (swipePad waits 100 ms after lifting the finger)
			if took := time.Since(start) - 100*time.Millisecond; took < 400*time.Millisecond {
				break
			} else if try == 10 {
				return fmt.Errorf("[swipe] %s: this machine is too slow for the check (the drag took %v)", name, took)
			}
		}
		if err := expect(ctx, lines, []check{{"[swipe] " + name + ": the first key only", keyEcho(code, "down", mods)}}); err != nil {
			return err
		}
		return expectNone(ctx, lines, "[swipe] "+name+": no swipe", regexp.MustCompile(`^SELFTEST (swipe|echo KEY .* down)`), 300*time.Millisecond)
	}
	if err := noSwipe("a drag from Space", "Space", "", "k-Space", "k-KeyG", "k-KeyA"); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	if err := flickPadKey(ctx, cdp, "k-KeyA", "c", nil); err != nil { // (moves 0 px)
		return err
	}
	if err := expect(ctx, lines, []check{down("[swipe] a tap is still a key", "KeyA")}); err != nil {
		return err
	}
	if err := js(`document.getElementById('nb-en').click(), 'ok'`); err != nil {
		return err
	}
	if err := noSwipe("EN off", "KeyT", "", letterKeys("the")...); err != nil {
		return err
	}
	if err := js(`document.getElementById('nb-en').click(), window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), 'ok'`); err != nil {
		return err
	}
	if err := noSwipe("a password field on the host", "KeyT", "", letterKeys("the")...); err != nil {
		return err
	}
	if err := js(`window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "m-ctrl"); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] a modifier is on", func(s sugState) bool { return s.Stop == "modifier" }); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	if err := swipePad(ctx, cdp, nil, letterKeys("the")...); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[swipe] a modifier on: the first key with it", regexp.MustCompile(`^SELFTEST echo KEY .*KeyT.* down`)}}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[swipe] a modifier on: no swipe", regexp.MustCompile(`^SELFTEST swipe`), 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[swipe] the Japanese input is on", func(s jaState) bool { return s.On && s.Stop == "" }); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := swipePad(ctx, cdp, nil, letterKeys("ae")...); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[swipe] Japanese: the first key went into the reading", func(s jaState) bool { return s.Reading == "あ" }); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-Escape"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[swipe] Japanese: no swipe, nothing sent", regexp.MustCompile(`^SELFTEST (swipe|echo (KEY|TEXT)) `), 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[swipe] back to the usual keys", func(s sugState) bool { return s.Stop == "" }); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
