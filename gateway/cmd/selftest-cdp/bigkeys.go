package main

// The big-key layout of the own keyboard (added 2026-12-24; web/softkeys.js bigKeys): the letters, the digits and
// symbols, and the function keys on pages of five rows. At each size, for each host OS and layout and on every page:
// nothing cut, outside, covered or scrolling (bigKeysFit). At one size, with real touches (bigKeysInput): every key
// sends what it says once, the modifiers stay on from page to page, a slide from a page key types one key and comes
// back, Enter repeats while held (also in the full keyboard), swipe typing, the Japanese input, a password field, the
// three-finger gesture, and the choice kept for narrow and wide windows.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

type bigKey struct {
	ID, Code, Kind, Label string
	Shift                 bool
}

type bigPage struct {
	Wrong                                 []string
	Keys                                  []bigKey
	Letter, MinW, RowH, Kbd, Pad, MinFont float64
	Letters                               string // where each letter is
	Space                                 float64
}

// bigKeysOnly (-big-keys): on the touch page, only the checks of this file (scripts/selftest-bigkeys.sh runs them
// beside the others).
var bigKeysOnly bool

func runBigKeys(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- big keys (the own keyboard with ten keys a row, on pages)")
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}
	if err := runMacKeys(ctx, cdp, lines); err != nil {
		return err
	}
	if err := runTouchBar(ctx, cdp, lines); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	// folded: the switch is off, the segments split the screen; then the HUD switch
	for i, s := range []struct{ w, h, fold int }{{816, 902, 451}, {951, 736, 368}, {382, 830, 415}, {390, 844, 0}, {470, 736, 0}, {669, 869, 0}} {
		if err := setFold(ctx, cdp, s.w, s.h, s.fold); err != nil {
			return err
		}
		name := fmt.Sprintf("%dx%d folded at %d", s.w, s.h, s.fold)
		if s.fold == 0 {
			name = fmt.Sprintf("%dx%d with the HUD switch", s.w, s.h)
			if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').checked || document.getElementById('nb-on').click(), 'ok'`); err != nil {
				return err
			}
		}
		time.Sleep(300 * time.Millisecond)
		if err := bigKeysFit(ctx, cdp, lines, name, fmt.Sprintf("%dx%d", s.w, s.h)); err != nil {
			return err
		}
		if i == 0 {
			if err := bigKeysInput(ctx, cdp, lines); err != nil {
				return err
			}
		}
	}
	if err := keyboardButton(ctx, cdp, lines); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	return setFold(ctx, cdp, 390, 844, 0)
}

var bigPages = []string{"abc", "num", "sym", "fn"}

func drawBig(ctx context.Context, cdp *client, platform, layout, page string, ja bool) (bigPage, error) {
	var p bigPage
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestBig(%q, %q, %q, %v)`, platform, layout, page, ja))
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return p, fmt.Errorf("[big] cannot draw the big keys: %s", v)
	}
	return p, nil
}

func bigKeysFit(ctx context.Context, cdp *client, lines <-chan string, name, file string) error {
	letter, minW, rowH, font := math.Inf(1), math.Inf(1), math.Inf(1), math.Inf(1)
	var pad float64
	for _, h := range []struct{ platform, layout string }{{"linux-wayland", "jp"}, {"linux-wayland", "us"}, {"windows", "jp"},
		{"windows", "us"}, {"macos", "jp"}, {"macos", "us"}} {
		for _, page := range bigPages {
			letters := ""
			for _, ja := range []bool{false, true} {
				p, err := drawBig(ctx, cdp, h.platform, h.layout, page, ja)
				if err != nil {
					return err
				}
				drainLines(ctx, lines, 5*time.Millisecond) // (as in sentBy)
				if hudShots != "" && h.platform == "linux-wayland" {
					time.Sleep(100 * time.Millisecond)
					if err := os.MkdirAll(hudShots, 0o700); err != nil {
						return err
					}
					in := map[bool]string{true: "ja", false: "en"}[ja]
					if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("big-%s-%s-%s-%s.png", file, h.layout, page, in))); err != nil {
						return err
					}
				}
				if len(p.Wrong) > 0 {
					return fmt.Errorf("[big] %s %s %s, page %s, Japanese %v: %s", name, h.platform, h.layout, page, ja, strings.Join(p.Wrong, "; "))
				}
				if page == "abc" {
					letter = math.Min(letter, p.Letter)
					if strings.Count(p.Letters, ",") != 25 || (ja && p.Letters != letters) {
						return fmt.Errorf("[big] %s %s %s: the letters with the Japanese input are at %s, without it at %s", name, h.platform, h.layout, p.Letters, letters)
					}
					letters = p.Letters
				}
				if p.Space < 2*p.MinW {
					return fmt.Errorf("[big] %s %s %s, page %s, Japanese %v: Space is %.1f px wide, less than two keys of %.1f", name, h.platform, h.layout, page, ja, p.Space, p.MinW)
				}
				minW, rowH, font, pad = math.Min(minW, p.MinW), math.Min(rowH, p.RowH), math.Min(font, p.MinFont), p.Pad
			}
		}
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestBig(null)`); err != nil {
		return err
	}
	fmt.Printf("  ✔ [big] %s: four pages for 3 OSes, jp and us, with and without the Japanese input: nothing cut, outside, covered or scrolling, and the 26 letters at the same places with the Japanese input as without; letter %.1f px wide, narrowest key %.1f, keys %.1f high, smallest label %.1f, trackpad %.0f\n",
		name, letter, minW, rowH, font, pad)
	return nil
}

// sentBy returns what the own keyboard sent while do ran and until wait after it. The page's lines are read while do
// runs: many keys write more of them than the channel holds, and a full channel stops the DevTools connection.
func sentBy(ctx context.Context, lines <-chan string, wait time.Duration, do func() error) (string, error) {
	drainLines(ctx, lines, 40*time.Millisecond)
	const prefix = "SELFTEST keyrow sent "
	var sent []string
	done := make(chan error, 1)
	go func() { done <- do() }()
	var t <-chan time.Time
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, prefix) {
				sent = append(sent, strings.TrimPrefix(l, prefix))
			}
		case err := <-done:
			if err != nil {
				return "", err
			}
			t = time.After(wait)
		case <-ctx.Done():
			return "", ctx.Err()
		case <-t:
			return strings.Join(sent, ", "), nil
		}
	}
}

func quickTap(ctx context.Context, cdp *client, x, y float64) error {
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil {
		return err
	}
	time.Sleep(15 * time.Millisecond)
	return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
}

func bigKeysInput(ctx context.Context, cdp *client, lines <-chan string) error {
	js := func(expr string) error { _, err := evaluate(ctx, cdp, expr); return err }
	str := func(expr string) (string, error) { return evaluate(ctx, cdp, expr) }
	tap := func(ids ...string) error {
		for _, id := range ids {
			x, y, err := padKeyPoint(ctx, cdp, id)
			if err != nil {
				return err
			}
			if err := quickTap(ctx, cdp, x, y); err != nil {
				return err
			}
			time.Sleep(30 * time.Millisecond)
		}
		return nil
	}
	want := func(name, sent string, do func() error) error {
		got, err := sentBy(ctx, lines, 150*time.Millisecond, do)
		if err != nil {
			return fmt.Errorf("[big] %s: %w", name, err)
		}
		if got != sent {
			return fmt.Errorf("[big] %s: sent %q, want %q", name, got, sent)
		}
		fmt.Printf("  ✔ [big] %s\n", name)
		return nil
	}
	press := func(code string) string { return code + ":down " + code + ":up" }
	hasKey := func(id string) (bool, error) {
		v, err := str(fmt.Sprintf(`String(!!document.querySelector('#nb-kbd button[data-id=%q]'))`, id))
		return v == "true", err
	}
	wantPage := func(name, id string) error {
		ok, err := hasKey(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("[big] %s: no key %s on the page shown", name, id)
		}
		fmt.Printf("  ✔ [big] %s\n", name)
		return nil
	}
	holdEnter := func(name string) error {
		x, y, err := padKeyPoint(ctx, cdp, "k-Enter")
		if err != nil {
			return err
		}
		got, err := sentBy(ctx, lines, 250*time.Millisecond, func() error {
			if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil {
				return err
			}
			time.Sleep(800 * time.Millisecond)
			return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
		})
		if err != nil {
			return err
		}
		n := strings.Count(got, press("Enter"))
		// (400 ms, then one each 50 ms: about 9; fewer on a busy machine)
		if n < 3 || n > 12 || strings.Count(got, ":down") != n {
			return fmt.Errorf("[big] %s: held for 0.8 s, Enter was sent %d times (%q)", name, n, got)
		}
		after, err := sentBy(ctx, lines, 250*time.Millisecond, func() error { return nil })
		if err != nil {
			return err
		}
		if after != "" {
			return fmt.Errorf("[big] %s: still sent %q after the finger lifted", name, after)
		}
		fmt.Printf("  ✔ [big] %s: Enter held for 0.8 s repeats (%d times) and stops when the finger lifts\n", name, n)
		return nil
	}

	if err := js(`window.__y2SelftestPad('linux-wayland', 'jp'), 'ok'`); err != nil {
		return err
	}
	if err := holdEnter("the full keyboard, Enter over two rows (jp)"); err != nil {
		return err
	}
	if err := js(`window.__y2SelftestPad(null), 'ok'`); err != nil {
		return err
	}

	// 1. Every key of every page, touched once
	for _, h := range []struct{ platform, layout string }{{"linux-wayland", "jp"}, {"linux-wayland", "us"},
		{"windows", "jp"}, {"windows", "us"}, {"macos", "jp"}, {"macos", "us"}} {
		count := 0
		for _, page := range bigPages {
			p, err := drawBig(ctx, cdp, h.platform, h.layout, page, false)
			if err != nil {
				return err
			}
			time.Sleep(50 * time.Millisecond)
			var wants []string
			var points [][2]float64
			for _, k := range p.Keys {
				if k.Kind != "key" || k.Code == "" { // (a combination: the unit tests)
					continue
				}
				w := press(k.Code)
				if k.Shift {
					w = "ShiftLeft:down " + w + " ShiftLeft:up"
				}
				x, y, err := padKeyPoint(ctx, cdp, k.ID)
				if err != nil {
					return err
				}
				wants, points = append(wants, w), append(points, [2]float64{x, y})
			}
			got, err := sentBy(ctx, lines, 300*time.Millisecond, func() error {
				for _, q := range points {
					if err := quickTap(ctx, cdp, q[0], q[1]); err != nil {
						return err
					}
					time.Sleep(10 * time.Millisecond)
				}
				return nil
			})
			if err != nil {
				return err
			}
			if got != strings.Join(wants, ", ") {
				return fmt.Errorf("[big] %s %s, page %s: its keys sent %q, want %q", h.platform, h.layout, page, got, strings.Join(wants, ", "))
			}
			count += len(wants)
		}
		fmt.Printf("  ✔ [big] %s %s: each of the %d keys of the four pages, touched, was sent once as it should\n", h.platform, h.layout, count)
	}
	if err := js(`window.__y2SelftestBig(null)`); err != nil {
		return err
	}

	// 2. The key of the strip switches; modifiers and pages
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := js(`document.getElementById('nb-size').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[big] A+ on the strip switched to the big keys", regexp.MustCompile(`^SELFTEST notebook keys=big width=wide$`)}}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	if err := want("Ctrl on the letters, then 1 on the digits: Ctrl+1", "ControlLeft:down Digit1:down Digit1:up ControlLeft:up", func() error { return tap("m-ctrl", "p-num", "k-Digit1") }); err != nil {
		return err
	}
	if err := wantPage("the digits stay until another page is chosen", "k-Digit1"); err != nil {
		return err
	}
	if err := want("Ctrl and Shift on two pages, then / on a third: Ctrl+Shift+/", "ControlLeft:down ShiftLeft:down Slash:down Slash:up ShiftLeft:up ControlLeft:up",
		func() error { return tap("m-ctrl", "p-abc", "m-shift", "p-num", "p-sym", "s-Slash") }); err != nil {
		return err
	}
	if err := want("Ctrl locked on the symbols, C and F5 on other pages, unlocked", "ControlLeft:down, "+press("KeyC")+", "+press("F5")+", ControlLeft:up", func() error {
		x, y, err := padKeyPoint(ctx, cdp, "m-ctrl")
		if err != nil {
			return err
		}
		if err := doubleTap(ctx, cdp, [2]float64{x, y}, [2]float64{x, y}); err != nil {
			return err
		}
		time.Sleep(400 * time.Millisecond)
		return tap("p-abc", "k-KeyC", "p-fn", "k-F5", "m-ctrl", "p-abc")
	}); err != nil {
		return err
	}

	// 3. A slide from the page key: one key, and the letters are back
	slide := func(from, to string) error {
		x, y, err := padKeyPoint(ctx, cdp, from)
		if err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		tx, ty, err := padKeyPoint(ctx, cdp, to)
		if err != nil {
			return err
		}
		for s := 1; s <= 8; s++ {
			f := float64(min(s, 7)) / 7
			if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {x + (tx-x)*f, y + (ty-y)*f}}); err != nil {
				return err
			}
			time.Sleep(16 * time.Millisecond)
		}
		time.Sleep(60 * time.Millisecond)
		return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
	}
	if err := want("a slide from 123 to 5 types it", press("Digit5"), func() error { return slide("p-num", "k-Digit5") }); err != nil {
		return err
	}
	if err := wantPage("and the letters are back", "k-KeyQ"); err != nil {
		return err
	}

	// 4. Beside A and L: theirs. Three fingers: the trackpad, nothing typed, the page as before
	edge, err := str(`(() => { const a = document.querySelector('[data-near=k-KeyA]').getBoundingClientRect(), l = document.querySelector('[data-near=k-KeyL]').getBoundingClientRect();
	  return JSON.stringify([[a.left + a.width / 2, a.top + a.height / 2], [l.left + l.width / 2, l.top + l.height / 2]]); })()`)
	if err != nil {
		return err
	}
	var gaps [2][2]float64
	if err := json.Unmarshal([]byte(edge), &gaps); err != nil {
		return fmt.Errorf("[big] the room beside A and L: %s", edge)
	}
	if err := want("a finger beside A or L types it", press("KeyA")+", "+press("KeyL"), func() error {
		for _, g := range gaps {
			if err := quickTap(ctx, cdp, g[0], g[1]); err != nil {
				return err
			}
			time.Sleep(30 * time.Millisecond)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := want("three fingers, one of them on 123: nothing is typed", "", func() error {
		pts := map[int][2]float64{}
		for i, id := range []string{"p-num", "k-KeyD", "k-KeyK"} {
			x, y, err := padKeyPoint(ctx, cdp, id)
			if err != nil {
				return err
			}
			pts[i+1] = [2]float64{x, y}
		}
		if err := touches(ctx, cdp, "touchStart", pts); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
	}); err != nil {
		return err
	}
	if err := wantPage("and the letters are still shown", "k-KeyQ"); err != nil {
		return err
	}
	if err := holdEnter("the big keys"); err != nil {
		return err
	}

	// 5. Swipe typing on the big letters
	drainLines(ctx, lines, 300*time.Millisecond)
	if err := js(`document.activeElement && document.activeElement.blur && document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	if err := setFace(ctx, cdp, "words"); err != nil {
		return err
	}
	defer func() { _ = setFace(ctx, cdp, "pointer") }()
	if err := swipePad(ctx, cdp, nil, letterKeys("the")...); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[big] a swipe over t, h, e: T", keyEcho("KeyT", "down", "")}, {"[big] H", keyEcho("KeyH", "down", "")}, {"[big] E", keyEcho("KeyE", "down", "")},
		{"[big] three keys", regexp.MustCompile(`^SELFTEST swipe words=\d+ keys=3 `)}}); err != nil {
		return err
	}

	// 6. The Japanese input: the long vowel mark in the bottom row, the brackets on the digits' page, the labels;
	// nothing is sent. The letters stay where they are when it is switched on, and when a password field stops it
	places := func() (string, error) {
		return str(`[...document.querySelectorAll('#nb-kbd button[data-id^="k-Key"]')].map((b) => { const r = b.getBoundingClientRect(); return [b.dataset.id, r.left, r.top, r.width, r.height].join(); }).join(' ')`)
	}
	before, err := places()
	if err != nil {
		return err
	}
	same := func(name string) error {
		now, err := places()
		if err != nil {
			return err
		}
		if strings.Count(now, "k-Key") != 26 || now != before {
			return fmt.Errorf("[big] %s: the letters moved: %s, before %s", name, now, before)
		}
		fmt.Printf("  ✔ [big] %s: the letters did not move\n", name)
		return nil
	}
	if err := tap("ja"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[big] the Japanese input is on", func(s jaState) bool { return s.On && s.Stop == "" }); err != nil {
		return err
	}
	labels := func(ids ...string) (string, error) {
		return str(fmt.Sprintf(`%s.map((id) => { const b = document.querySelector('#nb-kbd button[data-id="' + id + '"]'); return b ? b.textContent : '?'; }).join('')`, mustJSON(ids)))
	}
	if got, err := labels("long", "k-Comma", "k-Period"); err != nil || got != "ー、。" {
		return fmt.Errorf("[big] the punctuation keys show %q (%v), want ー、。", got, err)
	}
	if err := same("the Japanese input switched on"); err != nil {
		return err
	}
	if err := want("ko-hi- composes: nothing is sent", "", func() error {
		return tap("k-KeyK", "k-KeyO", "long", "k-KeyH", "k-KeyI", "long")
	}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[big] the reading is こーひー, and コーヒー is a candidate", func(s jaState) bool {
		return s.Reading == "こーひー" && s.Fresh && slices.Contains(s.Cands, "コーヒー")
	}); err != nil {
		return err
	}
	if err := want("Esc drops it", "", func() error { return tap("k-Escape") }); err != nil {
		return err
	}
	brackets := []string{"s-BracketRight", "s-Backslash"} // on jp
	if v, err := str(`window.Y2KeyInput.hostLayout()`); err != nil {
		return err
	} else if v != "jp" {
		brackets = []string{"s-BracketLeft", "s-BracketRight"}
	}
	if err := want("romaji, the brackets and the punctuation compose: nothing is sent", "", func() error {
		return tap("p-num", brackets[0], "p-abc", "k-KeyK", "k-KeyA", "long", "p-num", brackets[1], "p-abc", "k-Period")
	}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[big] the reading is 「かー」。", func(s jaState) bool { return s.Reading == "「かー」。" }); err != nil {
		return err
	}
	if err := want("Esc drops the reading", "", func() error { return tap("k-Escape") }); err != nil {
		return err
	}
	// the 12 keys and back
	if err := tapElement(ctx, cdp, "nb-12"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[big] 12 on the strip: the kana keys", func(s jaState) bool { return s.Mode == "flick" && s.FlickRows == 4 && s.KbdBottom <= s.InnerH }); err != nil {
		return err
	}
	if err := tap("layout"); err != nil {
		return err
	}
	if err := wantPage("ABC: the big letters again", "p-num"); err != nil {
		return err
	}

	// 7. A password field: the Japanese input stops, the digits and symbols are typed as they are
	if err := js(`window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), 'ok'`); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	if got, err := labels("long", "k-Comma", "k-Period"); err != nil || got != "-,." {
		return fmt.Errorf("[big] in a password field the punctuation keys show %q (%v), want -,.", got, err)
	}
	if err := same("the Japanese input stopped by a password field"); err != nil {
		return err
	}
	if err := want("the key of the long vowel mark types - there", press("Minus"), func() error { return tap("long") }); err != nil {
		return err
	}
	if err := want("a password field: 7 and - go as keys", press("Digit7")+", "+press("Minus"), func() error { return tap("p-num", "k-Digit7", "long", "p-abc") }); err != nil {
		return err
	}
	if err := js(`window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`); err != nil {
		return err
	}
	if err := tap("ja"); err != nil {
		return err
	}

	// 8. The choice is for windows of this width; back to the full keyboard with the setting
	kept, err := str(`[localStorage.getItem('y2-remote.notebook.keys.wide'), localStorage.getItem('y2-remote.notebook.keys.narrow')].join()`)
	if err != nil {
		return err
	}
	if kept != "big," {
		return fmt.Errorf("[big] the choice kept on the device is %q, want it for wide windows only", kept)
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	if err := js(`(() => { const s = document.getElementById('nb-keys'); s.value = 'full'; s.dispatchEvent(new Event('change')); return 'ok'; })()`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[big] kept for wide windows only; the setting switched back to the full keyboard", regexp.MustCompile(`^SELFTEST notebook keys=full width=wide$`)}}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	if err := wantPage("the full keyboard is back", "k-Digit1"); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	return nil
}

// keyboardButton checks the "Keyboard" button of the HUD (2026-12-24): it opens the keyboard used last and closes the
// one that is open; ⌨ on the strip and ⇄⌨ on the key row switch between the two; the big keys follow from the wide
// window to the narrow one while nothing is chosen there. It starts with a window of 669x869, the own keyboard shown by
// the switch, and leaves the switch on in 390x844.
func keyboardButton(ctx context.Context, cdp *client, lines <-chan string) error {
	type state struct {
		On, Shown, Ios, Pressed, Big bool
		Last                         string
	}
	is := func(name string, want state) error {
		var got state
		for range 20 {
			v, err := evaluate(ctx, cdp, `JSON.stringify({on: document.getElementById('nb-on').checked, shown: !document.getElementById('nb').hidden,
			  ios: document.activeElement === document.getElementById('sink'), pressed: document.getElementById('kbd-toggle').getAttribute('aria-pressed') === 'true',
			  big: !!document.querySelector('#nb-kbd button[data-id=p-num]'), last: localStorage.getItem('y2-remote.keyboard.last') || ''})`)
			if err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(v), &got); err != nil {
				return fmt.Errorf("[keyboard button] %s: %s", name, v)
			}
			if got == want {
				fmt.Printf("  ✔ [keyboard button] %s\n", name)
				return nil
			}
			time.Sleep(50 * time.Millisecond)
		}
		return fmt.Errorf("[keyboard button] %s: %+v, want %+v", name, got, want)
	}
	press := func(id string) error {
		defer drainLines(ctx, lines, 150*time.Millisecond)
		return tapElement(ctx, cdp, id)
	}
	size := func(w, h, fold int) error {
		if err := setFold(ctx, cdp, w, h, fold); err != nil {
			return err
		}
		drainLines(ctx, lines, 300*time.Millisecond)
		return nil
	}
	js := func(expr string) error { _, err := evaluate(ctx, cdp, expr); return err }
	if err := js(`document.getElementById('nb-size').click(), 'ok'`); err != nil { // the big keys, chosen in the wide window
		return err
	}
	if err := size(390, 844, 0); err != nil {
		return err
	}
	own := state{On: true, Shown: true, Pressed: true, Big: true, Last: "own"}
	if err := is("the big keys chosen in a wide window are there in the narrow one too", own); err != nil {
		return err
	}
	if err := press("nb-ios"); err != nil {
		return err
	}
	ios := state{Ios: true, Pressed: true, Big: true, Last: "ios"}
	if err := is("⌨ on the strip: the device's keyboard, the switch goes off", ios); err != nil {
		return err
	}
	if err := js(`window.__y2SelftestKeyboard(320)`); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := tapRowButton(ctx, cdp, "own", 60*time.Millisecond); err != nil {
		return err
	}
	if err := js(`window.__y2SelftestKeyboard(0)`); err != nil {
		return err
	}
	if err := is("⇄⌨ on the key row: back to the own one", own); err != nil {
		return err
	}
	closed := state{Big: true, Last: "own"}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := is("the button closes the own one", closed); err != nil {
		return err
	}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := is("pressed again it opens the own one, used last", own); err != nil {
		return err
	}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := size(844, 390, 0); err != nil {
		return err
	}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := is("a phone held sideways has no room for it: the device's keyboard", ios); err != nil {
		return err
	}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := is("and the button closes that", state{Big: true, Last: "ios"}); err != nil {
		return err
	}
	// folded: there by itself, without the switch
	if err := size(816, 902, 451); err != nil {
		return err
	}
	if err := is("folded: the own keyboard by itself", state{Shown: true, Pressed: true, Big: true, Last: "ios"}); err != nil {
		return err
	}
	if err := press("kbd-toggle"); err != nil {
		return err
	}
	if err := is("folded: the button closes it", state{Big: true, Last: "ios"}); err != nil {
		return err
	}
	if err := size(816, 902, 0); err != nil {
		return err
	}
	if err := size(816, 902, 451); err != nil {
		return err
	}
	if err := is("unfolded and folded again: it is back", state{Shown: true, Pressed: true, Big: true, Last: "ios"}); err != nil {
		return err
	}
	if err := size(390, 844, 0); err != nil {
		return err
	}
	if err := js(`document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	return is("the switch in the settings opens the same", own)
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}
