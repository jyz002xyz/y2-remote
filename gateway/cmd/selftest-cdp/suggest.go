package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Word suggestions of the own keyboard (E1, added 2026-12-22; web/suggest.js). Checked in the notebook layout: the
// dictionary comes from /dict/ with a long cache; typing "teh" on the own keyboard shows "the" first, and tapping it
// sends three Backspaces and "the " as keys; the strip is empty (and the word forgotten) with EN off, a modifier on,
// the key-input field or the iOS keyboard focused, a secure scene, and after a trackpad tap; learning is off unless
// turned on, then counts a finished word in localStorage, and "Forget learned words" removes it.

type sugState struct {
	Words      int
	URL, Cache string
	Shown      []string
	Stop       string
	WordLen    int
	Learn      bool
	Learned    int
	Stored     *string
	Trace      bool // a swipe's path is shown (E2; swipe.go)
}

func suggestState(ctx context.Context, cdp *client) (sugState, error) {
	var s sugState
	v, err := evaluate(ctx, cdp, `window.__y2SelftestSuggest()`)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return s, fmt.Errorf("cannot read the suggestion state: %s", v)
	}
	return s, nil
}

// tapSuggestion taps the i-th word of the strip
func tapSuggestion(ctx context.Context, cdp *client, i int) error {
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const b = document.querySelectorAll('#nb-sug button.sug')[%d]; if (!b) return 'none';
	  const r = b.getBoundingClientRect(); return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`, i))
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return fmt.Errorf("the strip has no word %d (%s)", i, v)
	}
	return tapAt(ctx, cdp, p.X, p.Y)
}

// typePad taps the keys of lower-case text (letters, spaces, commas) on the own keyboard
func typePad(ctx context.Context, cdp *client, word string) error {
	for _, c := range word {
		id := "k-Key" + strings.ToUpper(string(c))
		switch c {
		case ' ':
			id = "k-Space"
		case ',':
			id = "k-Comma"
		}
		if err := tapPadKey(ctx, cdp, id); err != nil {
			return err
		}
	}
	return nil
}

// waitSuggest waits until the strip's state passes ok (the strip is drawn right after each key)
func waitSuggest(ctx context.Context, cdp *client, name string, ok func(sugState) bool) (sugState, error) {
	var s sugState
	var err error
	for i := 0; i < 40; i++ {
		if s, err = suggestState(ctx, cdp); err != nil {
			return s, err
		}
		if ok(s) {
			fmt.Printf("  ✔ %s (shown %v, stop %s)\n", name, s.Shown, s.Stop)
			return s, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return s, fmt.Errorf("%s: shown %v, stop %s, word length %d", name, s.Shown, s.Stop, s.WordLen)
}

func notebookSuggest(ctx context.Context, cdp *client, lines <-chan string) error {
	drainLines(ctx, lines, 200*time.Millisecond)
	// 1. The dictionary: loaded from /dict/ (the name with the content's fingerprint) and cached for long
	s, err := waitSuggest(ctx, cdp, "[suggest] the English dictionary is loaded", func(s sugState) bool { return s.Words > 40000 })
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`^/dict/en\.[0-9a-f]{16}\.txt$`).MatchString(s.URL) || s.Cache != "private, max-age=31536000, immutable" {
		return fmt.Errorf("[suggest] the dictionary %s came with Cache-Control %q", s.URL, s.Cache)
	}
	fmt.Printf("  ✔ [suggest] the dictionary %s (%d words) is cached for long (%s)\n", s.URL, s.Words, s.Cache)
	if s.Learn || s.Learned != 0 || s.Stored != nil {
		return fmt.Errorf("[suggest] learning is not off by default (learn %v, %d words, stored %v)", s.Learn, s.Learned, s.Stored != nil)
	}
	fmt.Println("  ✔ [suggest] learning is off by default and nothing is stored")

	// 2. "teh": "the" first; tapping it replaces the word: three Backspaces, then "the " as keys
	if err := typePad(ctx, cdp, "teh"); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, `[suggest] "teh" typed: "the" is the first word`, func(s sugState) bool {
		return s.Stop == "" && s.WordLen == 3 && len(s.Shown) > 0 && s.Shown[0] == "the"
	}); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := tapSuggestion(ctx, cdp, 0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[suggest] tapping it sent 3 Backspaces and 4 keys", regexp.MustCompile(`^SELFTEST suggest applied backspaces=3 keys=4 kind=0$`)},
		{"[suggest] Backspace reached the mock", keyEcho("Backspace", "down", "")},
		{"[suggest] then T", keyEcho("KeyT", "down", "")},
		{"[suggest] then H", keyEcho("KeyH", "down", "")},
		{"[suggest] then E", keyEcho("KeyE", "down", "")},
		{"[suggest] then Space", keyEcho("Space", "down", "")},
	}); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[suggest] after the replacement the strip is empty", func(s sugState) bool { return s.WordLen == 0 && len(s.Shown) == 0 }); err != nil {
		return err
	}

	// 3. Off conditions: each empties the strip (and a break forgets the word)
	type stopCase struct {
		name, want string
		on, off    func() error
	}
	js := func(expr string) func() error {
		return func() error { _, err := evaluate(ctx, cdp, expr); return err }
	}
	cases := []stopCase{
		{"EN off", "off", func() error { return tapElement(ctx, cdp, "nb-en") }, func() error { return tapElement(ctx, cdp, "nb-en") }},
		{"a modifier on (Ctrl)", "modifier", func() error { return tapPadKey(ctx, cdp, "m-ctrl") }, func() error {
			time.Sleep(400 * time.Millisecond) // past the double tap: the second tap turns it off
			return tapPadKey(ctx, cdp, "m-ctrl")
		}},
		{"the key-input field focused", "keyfield", func() error {
			if err := openHudTab(ctx, cdp, "input"); err != nil { // the field is in the Input tab
				return err
			}
			return js(`document.getElementById('kf-input').focus(), 'ok'`)()
		}, func() error {
			if err := js(`document.activeElement.blur(), 'ok'`)(); err != nil {
				return err
			}
			return setDetails(ctx, cdp, lines, false)
		}},
		{"the iOS keyboard (the input field focused)", "ios", js(`document.getElementById('sink').focus(), 'ok'`), js(`document.activeElement.blur(), 'ok'`)},
		{"a password field on the host", "scene", js(`window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), 'ok'`),
			js(`window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`)},
	}
	for _, c := range cases {
		if err := typePad(ctx, cdp, "teh"); err != nil {
			return err
		}
		if _, err := waitSuggest(ctx, cdp, "[suggest] typed again before: "+c.name, func(s sugState) bool { return len(s.Shown) > 0 }); err != nil {
			return err
		}
		if err := c.on(); err != nil {
			return err
		}
		if _, err := waitSuggest(ctx, cdp, "[suggest] empty strip: "+c.name, func(s sugState) bool { return s.Stop == c.want && len(s.Shown) == 0 }); err != nil {
			return err
		}
		if err := c.off(); err != nil {
			return err
		}
		if _, err := waitSuggest(ctx, cdp, "[suggest] usable again after: "+c.name, func(s sugState) bool { return s.Stop == "" }); err != nil {
			return err
		}
		// end the word on the mock either way (a modifier keeps it: Shift for a capital letter does)
		if err := typePad(ctx, cdp, " "); err != nil {
			return err
		}
	}
	// a trackpad tap (the caret may move on the host) forgets the word
	if err := typePad(ctx, cdp, "teh"); err != nil {
		return err
	}
	g, err := notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	if err := padTap(ctx, cdp, 1, (g.Pad.L+g.Pad.R)/2, (g.Pad.T+g.Pad.B)/2); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[suggest] a trackpad tap forgot the word", func(s sugState) bool { return s.WordLen == 0 && len(s.Shown) == 0 }); err != nil {
		return err
	}

	// 4. Learning: on, a word of a sentence is counted on this device; "Forget learned words" removes it
	if _, err := evaluate(ctx, cdp, `document.getElementById('sug-learn').click(), 'ok'`); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond) // not a tap-then-drag after the trackpad tap
	if err := typePad(ctx, cdp, "xylo "); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, "[suggest] learning on: a word alone is not counted yet", func(s sugState) bool { return s.Learn && s.WordLen == 0 && s.Learned == 0 }); err != nil {
		return err
	}
	if err := typePad(ctx, cdp, "xylo, "); err != nil {
		return err
	}
	s, err = waitSuggest(ctx, cdp, "[suggest] learning on: the word of a sentence was counted", func(s sugState) bool { return s.Learn && s.Learned == 1 })
	if err != nil {
		return err
	}
	if s.Stored == nil || !strings.Contains(*s.Stored, `"xylo"`) {
		return fmt.Errorf("[suggest] the learned word is not in localStorage: %v", s.Stored)
	}
	fmt.Println("  ✔ [suggest] the learned word is kept in localStorage on this device")
	// Still learning: what is typed on the lock screen or into a password field is not kept, not even once the scene is
	// normal again and typing goes on
	for _, scene := range []string{"password", "locked", "unknown"} {
		if err := js(fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: '%s'}), 'ok'`, scene))(); err != nil {
			return err
		}
		drainLines(ctx, lines, 200*time.Millisecond) // lines holds 256, and each key makes about ten
		if err := typePad(ctx, cdp, "zqx, zqx"); err != nil {
			return err
		}
		drainLines(ctx, lines, 200*time.Millisecond)
		if _, err := waitSuggest(ctx, cdp, "[suggest] learning on: no word is held in the scene "+scene, func(s sugState) bool {
			return s.Stop == "scene" && s.Learn && s.WordLen == 0 && s.Learned == 1
		}); err != nil {
			return err
		}
		if err := js(`window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`)(); err != nil {
			return err
		}
		if err := typePad(ctx, cdp, ", "); err != nil {
			return err
		}
		kept, err := evaluate(ctx, cdp, `JSON.stringify([Object.entries(localStorage), Object.entries(sessionStorage)])`)
		if err != nil {
			return err
		}
		if s, err = suggestState(ctx, cdp); err != nil {
			return err
		}
		if s.Learned != 1 || strings.Contains(kept, "zqx") || !strings.Contains(kept, "xylo") {
			return fmt.Errorf("[suggest] scene %s: %d words are learned, and the page's storage has %s", scene, s.Learned, kept)
		}
		fmt.Println("  ✔ [suggest] learning on: nothing typed in the scene " + scene + " is in the page's storage")
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('sug-forget').click(), 'ok'`); err != nil {
		return err
	}
	if _, err := waitSuggest(ctx, cdp, `[suggest] "Forget learned words" removed them`, func(s sugState) bool { return s.Learned == 0 && s.Stored == nil }); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('sug-learn').click(), 'ok'`); err != nil {
		return err
	}
	if s, err = suggestState(ctx, cdp); err != nil {
		return err
	}
	if s.Learn {
		return fmt.Errorf("[suggest] learning did not turn off again")
	}
	if s.Stop != "" {
		return fmt.Errorf("[suggest] the strip stays off at the end: %s", s.Stop)
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
