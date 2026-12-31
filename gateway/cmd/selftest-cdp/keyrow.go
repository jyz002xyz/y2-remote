package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

// The key row and the layout while a software keyboard is open (F1, added 2026-12-21). Checked on the touch page
// (iPhone-like): headless Chrome has no software keyboard, so the page's __y2SelftestKeyboard makes the visible area
// shorter as an iOS keyboard does. The row's buttons are tapped with touch events; characters typed meanwhile are put in
// with Input.insertText (like the iOS keyboard). The mock helper echoes every KEY and TEXT.

type kbGeom struct {
	Stage   rect    `json:"stage"`
	Hud     rect    `json:"hud"`
	Row     *rect   `json:"row"`
	Visible float64 `json:"visible"`
	Layout  string  `json:"layout"`
	Docked  bool    `json:"docked"`
}

// keyboardGeom simulates a software keyboard kbH pixels high (0: none) and returns the page's layout.
func keyboardGeom(ctx context.Context, cdp *client, kbH int) (kbGeom, error) {
	var g kbGeom
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestKeyboard(%d)`, kbH))
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("cannot get the keyboard layout: %s", v)
	}
	row := "hidden"
	if g.Row != nil {
		row = g.Row.String()
	}
	fmt.Printf("  keyboard %d px: layout %s, video %s, HUD %s, key row %s (docked %v), visible height %.0f\n", kbH, g.Layout, g.Stage, g.Hud, row, g.Docked, g.Visible)
	return g, nil
}

// checkToastPlace checks where the shown notice is (M-11, 2026-12-22): inside the visible area, clear of the HUD (its
// bar and the details) and the key row; with the keyboard open (kb), right above the HUD, so that it is next to the
// key row being pressed.
func checkToastPlace(ctx context.Context, cdp *client, name string, kb bool) error {
	v, err := evaluate(ctx, cdp, `window.__y2SelftestToast()`)
	if err != nil {
		return err
	}
	var p struct {
		Toast, Hud, Details, Row *rect
		Vtop, Vbottom            float64
		Layout                   string
	}
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return fmt.Errorf("cannot measure the notice: %s", v)
	}
	if p.Toast == nil {
		return fmt.Errorf("[notice] %s: the notice is not shown", name)
	}
	const tol = 1.0
	t := *p.Toast
	if t.T < p.Vtop-tol || t.B > p.Vbottom+tol {
		return fmt.Errorf("[notice] %s: the notice %s is outside the visible area (%.0f to %.0f)", name, t, p.Vtop, p.Vbottom)
	}
	overlaps := func(r *rect) bool { return r != nil && r.L < t.R && t.L < r.R && r.T < t.B-tol && t.T+tol < r.B }
	for _, o := range []struct {
		what string
		r    *rect
	}{{"the HUD", p.Hud}, {"the details", p.Details}, {"the key row", p.Row}} {
		if overlaps(o.r) {
			return fmt.Errorf("[notice] %s: the notice %s overlaps %s %s", name, t, o.what, o.r)
		}
	}
	if kb {
		top := p.Hud.T
		if p.Details != nil && p.Details.T < top {
			top = p.Details.T
		}
		if p.Layout != "kbd" || t.B > top+tol || top-t.B > 16 {
			return fmt.Errorf("[notice] %s: with the keyboard open the notice %s is not right above the HUD %s (layout %s)", name, t, p.Hud, p.Layout)
		}
	}
	fmt.Printf("  ✔ [notice] %s: %s, inside the visible area (%.0f to %.0f), clear of the HUD and the key row\n", name, t, p.Vtop, p.Vbottom)
	return nil
}

// rowButton finds the middle of the key row's button with data-id id.
func rowButton(ctx context.Context, cdp *client, id string) (at [2]float64, err error) {
	// the row scrolls sideways: bring the button into view first (F5 is beyond the screen's width)
	js := fmt.Sprintf(`(() => { const b = document.querySelector('#keyrow button[data-id=%q]'); if (!b) return 'none';
	  b.scrollIntoView({block: 'nearest', inline: 'nearest'}); const r = b.getBoundingClientRect(); return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`, id)
	v, err := evaluate(ctx, cdp, js)
	if err != nil {
		return at, err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return at, fmt.Errorf("the key row has no button %s (%s)", id, v)
	}
	return [2]float64{p.X, p.Y}, nil
}

// tapRowButton taps the key row's button with data-id id (hold: how long the finger stays down).
func tapRowButton(ctx context.Context, cdp *client, id string, hold time.Duration) error {
	at, err := rowButton(ctx, cdp, id)
	if err != nil {
		return err
	}
	if err := touchEvent(ctx, cdp, "touchStart", at); err != nil {
		return err
	}
	time.Sleep(hold)
	return touchEvent(ctx, cdp, "touchEnd")
}

func activeID(ctx context.Context, cdp *client) (string, error) {
	return evaluate(ctx, cdp, `document.activeElement && document.activeElement.id`)
}

func keyEcho(code, dir, mods string) *regexp.Regexp {
	return regexp.MustCompile(`^SELFTEST echo KEY ` + code + ` ` + dir + ` mods=\[` + regexp.QuoteMeta(mods) + `\] `)
}

func runKeyrow(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- key row and the layout with the keyboard open (F1)")
	// The input field takes the focus ("keyboard" button); the key-input check left the details open
	if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] the keyboard button focused the input field", regexp.MustCompile(`^SELFTEST keyboard open$`)}}); err != nil {
		return err
	}

	// 1. A keyboard of 320 px: the key row right above it, the HUD bar above the row, the video above the bar
	g, err := keyboardGeom(ctx, cdp, 320)
	if err != nil {
		return err
	}
	const tol = 1.0
	switch {
	case g.Layout != "kbd":
		return fmt.Errorf("[F1] the HUD is not in the keyboard layout (%s)", g.Layout)
	case g.Row == nil || !g.Docked:
		return errors.New("[F1] the key row is not shown above the keyboard")
	case math.Abs(g.Row.B-g.Visible) > tol:
		return fmt.Errorf("[F1] the key row %s does not end at the top of the keyboard (%.0f)", g.Row, g.Visible)
	case g.Hud.B > g.Row.T+tol:
		return fmt.Errorf("[F1] the HUD %s overlaps the key row %s", g.Hud, g.Row)
	case g.Stage.B > g.Hud.T+tol || g.Stage.T < -tol || g.Stage.B-g.Stage.T < g.Visible/4-tol:
		return fmt.Errorf("[F1] the video %s is not above the HUD %s with at least a quarter of the visible height", g.Stage, g.Hud)
	}
	fmt.Println("  ✔ [F1] key row above the keyboard, HUD above it, video in the rest of the visible area")

	// 1b. M-11 (2026-12-22): Ctrl tapped while the IME is composing. The notice is shown at once (it used to wait for the
	//     next composition, and Ctrl stayed on for the next key), right above the HUD, also when Safari has scrolled
	//     the visible area down; the committed text arrives as text, without Ctrl
	if _, err := cdp.call(ctx, "Input.imeSetComposition", map[string]any{"text": "にほん", "selectionStart": 3, "selectionEnd": 3}); err != nil {
		return err
	}
	if err := tapRowButton(ctx, cdp, "ctrl", 60*time.Millisecond); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[key row] Ctrl tapped while composing", regexp.MustCompile(`^SELFTEST keyrow ctrl once$`)},
		{"[key row] the notice at once, Ctrl turned off", regexp.MustCompile(`^SELFTEST keyrow composing notice$`)},
	}); err != nil {
		return err
	}
	if err := checkToastPlace(ctx, cdp, "keyboard open", true); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestKeyboard(320, 120)`); err != nil {
		return err
	}
	if err := checkToastPlace(ctx, cdp, "keyboard open, visible area scrolled down 120 px", true); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestKeyboard(320, 0)`); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "日本"}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] the committed text arrived as text", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本"`)}}); err != nil {
		return err
	}
	ctrlKey := regexp.MustCompile(`^SELFTEST echo KEY ControlLeft `)
	for wait := time.After(400 * time.Millisecond); ; {
		var l string
		select {
		case l = <-lines:
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
		if l == "" {
			break
		}
		if ctrlKey.MatchString(l) {
			return errors.New("[key row] Ctrl reached the host after it was turned off while composing")
		}
	}
	fmt.Println("  ✔ [key row] Ctrl tapped while composing: notice at once, Ctrl off, the text committed as text")

	// 2. Ctrl once, then a character from the keyboard: Ctrl+C reaches the host as keys, and the next character is text
	if err := tapRowButton(ctx, cdp, "ctrl", 60*time.Millisecond); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] Ctrl tapped: once", regexp.MustCompile(`^SELFTEST keyrow ctrl once$`)}}); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "c"}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[key row] Ctrl pressed before the character", keyEcho("ControlLeft", "down", "ctrl")},
		{"[key row] c arrived as KeyC with Ctrl", keyEcho("KeyC", "down", "ctrl")},
		{"[key row] Ctrl released after the character", keyEcho("ControlLeft", "up", "")},
	}); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "c"}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] the next character is text again (Ctrl was once)", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "c"`)}}); err != nil {
		return err
	}

	// 3. Ctrl locked (two quick taps), Tab twice, unlocked: Ctrl stays down on the host meanwhile
	ctrl, err := rowButton(ctx, cdp, "ctrl")
	if err != nil {
		return err
	}
	if err := doubleTap(ctx, cdp, ctrl, ctrl); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[key row] two quick taps locked Ctrl", regexp.MustCompile(`^SELFTEST keyrow ctrl locked$`)},
		{"[key row] locking pressed Ctrl on the host", keyEcho("ControlLeft", "down", "ctrl")},
	}); err != nil {
		return err
	}
	for i := 0; i < 2; i++ {
		if err := tapRowButton(ctx, cdp, "tab", 60*time.Millisecond); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{
			{fmt.Sprintf("[key row] Tab %d with Ctrl held", i+1), keyEcho("Tab", "up", "ctrl")},
		}); err != nil {
			return err
		}
	}
	if a, err := activeID(ctx, cdp); err != nil {
		return err
	} else if a != "sink" {
		return fmt.Errorf("[key row] the input field lost the focus to %q (the keyboard would close)", a)
	}
	fmt.Println("  ✔ [key row] the input field kept the focus (the keyboard stays open)")
	if err := tapRowButton(ctx, cdp, "ctrl", 60*time.Millisecond); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] a tap on the locked Ctrl released it", keyEcho("ControlLeft", "up", "")}}); err != nil {
		return err
	}

	// 4. A long press sends the modifier alone (Shift down and up; the forbidden ShiftLeft release is expected here)
	allowShiftUp = true
	err = func() error {
		defer func() { allowShiftUp = false }()
		if err := tapRowButton(ctx, cdp, "shift", 700*time.Millisecond); err != nil {
			return err
		}
		return expect(ctx, lines, []check{
			{"[key row] a long press on Shift pressed it alone", keyEcho("ShiftLeft", "down", "shift")},
			{"[key row] and released it", keyEcho("ShiftLeft", "up", "")},
		})
	}()
	if err != nil {
		return err
	}

	// 5. The other page (Home, End, ..., F1 to F12)
	if err := tapMore(ctx, cdp); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] the more button showed the second page", regexp.MustCompile(`^SELFTEST keyrow page 1$`)}}); err != nil {
		return err
	}
	if err := tapRowButton(ctx, cdp, "f5", 60*time.Millisecond); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] F5 arrived", keyEcho("F5", "up", "")}}); err != nil {
		return err
	}
	if err := tapMore(ctx, cdp); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] back to the first page", regexp.MustCompile(`^SELFTEST keyrow page 0$`)}}); err != nil {
		return err
	}

	// 6. The key-input field hides the row (its own keyboard types into the field; it is in the Input tab)
	if err := selectTab(ctx, cdp, "input"); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('kf-input').focus()`); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	if g, err = keyboardGeom(ctx, cdp, 320); err != nil {
		return err
	}
	if g.Row != nil {
		return errors.New("[key row] the row is shown while the key-input field has the focus")
	}
	fmt.Println("  ✔ [key row] hidden while the key-input field has the focus")

	// 7. The keyboard closes: back to the usual layout, the row hidden (not "also without the keyboard")
	if _, err := evaluate(ctx, cdp, `document.getElementById('kf-input').blur()`); err != nil {
		return err
	}
	if g, err = keyboardGeom(ctx, cdp, 0); err != nil {
		return err
	}
	if g.Layout == "kbd" || g.Row != nil {
		return fmt.Errorf("[F1] the keyboard layout or the key row stayed after the keyboard closed (%s)", g.Layout)
	}
	fmt.Println("  ✔ [F1] back to the usual layout after the keyboard closed")

	// 8. "Also without the keyboard": the row under the HUD bar
	if _, err := evaluate(ctx, cdp, `document.getElementById('keyrow-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] turned on without the keyboard", regexp.MustCompile(`^SELFTEST keyrow shown without keyboard=true$`)}}); err != nil {
		return err
	}
	if g, err = keyboardGeom(ctx, cdp, 0); err != nil {
		return err
	}
	if g.Row == nil || g.Docked {
		return errors.New("[key row] not shown in the HUD with \"also without the keyboard\"")
	}
	fmt.Println("  ✔ [key row] shown in the HUD without the keyboard")
	if _, err := evaluate(ctx, cdp, `document.getElementById('keyrow-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[key row] turned off again", regexp.MustCompile(`^SELFTEST keyrow shown without keyboard=false$`)}}); err != nil {
		return err
	}
	// Lay the page out now (the change above is laid out in the next animation frame): the following checks tap
	// positions computed from the current layout
	if g, err = keyboardGeom(ctx, cdp, 0); err != nil {
		return err
	}
	if g.Row != nil {
		return errors.New("[key row] still shown after turning it off")
	}
	time.Sleep(200 * time.Millisecond)

	// 9. T-1: the notice when committed text could not be typed on the host (the gateway's forwarding of
	//    text_undelivered is tested in Go; here only the page)
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'text_undelivered'})`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[T-1] showed the notice that the text was not typed on the host", regexp.MustCompile(`^SELFTEST text_undelivered shown$`)}}); err != nil {
		return err
	}
	// The notice without the keyboard: at the top of the visible area, clear of the HUD (M-11)
	if err := checkToastPlace(ctx, cdp, "keyboard closed", false); err != nil {
		return err
	}
	// The notice that the desktop will not be locked after use (the forwarding is tested in Go, too)
	for _, reason := range []string{"seated", "unclear", "failed"} {
		if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'no_lock', reason: '`+reason+`'})`); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[no_lock] showed the notice: " + reason, regexp.MustCompile(`^SELFTEST no_lock ` + reason + `$`)}}); err != nil {
			return err
		}
	}
	return checkToastPlace(ctx, cdp, "no lock after use", false)
}

// tapMore taps the key row's "more" button.
func tapMore(ctx context.Context, cdp *client) error {
	v, err := evaluate(ctx, cdp, `(() => { const b = document.querySelector('#keyrow button.more'); if (!b) return 'none';
	  b.scrollIntoView({block: 'nearest', inline: 'nearest'}); const r = b.getBoundingClientRect();
	  return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`)
	if err != nil {
		return err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return fmt.Errorf("the key row has no more button (%s)", v)
	}
	return tapAt(ctx, cdp, p.X, p.Y)
}
