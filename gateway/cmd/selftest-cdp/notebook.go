package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

// The notebook layout (Duo stage 2, added 2026-12-22). A folded iPhone Duo reports two viewport segments one above
// the other; headless Chrome reports them when Emulation.setDeviceMetricsOverride is given a horizontal displayFeature
// (the fold). The sizes are those measured for the Duo (width 382 to 951, height 368 to 902 per part, 2026-12-21).
// Checked: the video in the top part; in the bottom part the HUD bar, the own keyboard and the trackpad, all inside
// the window without scrolling; a notice clear of them; keys, modifiers, a three-finger gesture on the keyboard (G2),
// trackpad moves, clicks and drags reaching the mock helper; the ⌨ key focusing the input field; the HUD switch.

type nbGeom struct {
	On                              bool
	Source, Layout                  string
	Stage, Video, Hud, Nb, Kbd, Pad *rect
	Strip                           *rect // the word suggestions (E1), between the bar and the keyboard
	Details, Row, Toast             *rect
	Keys, Outside, Narrow           int
	ScrollW, ScrollH, W, H, X, Y    float64
	VidW, VidH                      float64 // the video's resolution
	SaR, SaB                        float64 // env(safe-area-inset-right, -bottom) as the page sees them
}

func notebookGeom(ctx context.Context, cdp *client, notice string) (nbGeom, error) {
	var g nbGeom
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestNotebook(%q)`, notice))
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("cannot measure the notebook layout: %s", v)
	}
	return g, nil
}

// checkNotebookGeom checks the placement with the split at fold (the top of the bottom part).
func checkNotebookGeom(g nbGeom, name string, fold float64) error {
	const tol = 1.0
	switch {
	case !g.On || g.Layout != "notebook":
		return fmt.Errorf("[notebook] %s: not in the notebook layout (on %v, layout %s)", name, g.On, g.Layout)
	case g.Stage == nil || g.Hud == nil || g.Nb == nil || g.Kbd == nil || g.Pad == nil:
		return fmt.Errorf("[notebook] %s: a part is not shown", name)
	case g.Stage.T < -tol || g.Stage.B > fold+tol || g.Stage.B-g.Stage.T < fold/2:
		return fmt.Errorf("[notebook] %s: the video area %s is not the top part (fold %.0f)", name, g.Stage, fold)
	case g.Video == nil || g.Video.B > g.Stage.B+tol:
		return fmt.Errorf("[notebook] %s: the video %v reaches below its area %s", name, g.Video, g.Stage)
	case g.Hud.T < fold-tol || g.Hud.B > g.Kbd.T+tol:
		return fmt.Errorf("[notebook] %s: the HUD bar %s is not at the top of the bottom part (fold %.0f, keyboard %s)", name, g.Hud, fold, g.Kbd)
	case g.Strip == nil || g.Strip.T < g.Hud.B-tol || g.Strip.B > g.Kbd.T+tol || g.Strip.B-g.Strip.T < 20 || g.Strip.R > g.W+tol:
		return fmt.Errorf("[notebook] %s: the suggestion strip %v is not between the bar %s and the keyboard %s", name, g.Strip, g.Hud, g.Kbd)
	case g.Kbd.B > g.Pad.T+tol || g.Pad.B > g.H+tol || g.Pad.B-g.Pad.T < 40: // (a low bar)
		return fmt.Errorf("[notebook] %s: the keyboard %s and the trackpad %s do not fit under the bar (window height %.0f)", name, g.Kbd, g.Pad, g.H)
	case g.Kbd.R > g.W+tol || g.Pad.R > g.W+tol:
		return fmt.Errorf("[notebook] %s: the keyboard %s or the trackpad %s is wider than the window (%.0f)", name, g.Kbd, g.Pad, g.W)
	case g.Keys < 60 || g.Outside > 0 || g.Narrow > 0:
		return fmt.Errorf("[notebook] %s: %d keys, %d outside the keyboard, %d narrower than 14 px", name, g.Keys, g.Outside, g.Narrow)
	case g.ScrollW > g.W+tol || g.ScrollH > g.H+tol:
		return fmt.Errorf("[notebook] %s: the page scrolls (%.0fx%.0f in a %.0fx%.0f window)", name, g.ScrollW, g.ScrollH, g.W, g.H)
	case g.Row != nil:
		return fmt.Errorf("[notebook] %s: the key row %s is shown as well", name, g.Row)
	}
	if g.Toast != nil {
		t := *g.Toast
		overlaps := func(r *rect) bool { return r != nil && r.L < t.R && t.L < r.R && r.T < t.B-tol && t.T+tol < r.B }
		if t.T < -tol || t.B > fold+tol {
			return fmt.Errorf("[notebook] %s: the notice %s is not over the video (fold %.0f)", name, t, fold)
		}
		for _, o := range []struct {
			what string
			r    *rect
		}{{"the HUD", g.Hud}, {"the details", g.Details}, {"the keyboard", g.Kbd}, {"the trackpad", g.Pad}} {
			if overlaps(o.r) {
				return fmt.Errorf("[notebook] %s: the notice %s overlaps %s %s", name, t, o.what, o.r)
			}
		}
	}
	fmt.Printf("  ✔ [notebook] %s: video %s, bar %s, suggestions %s, keyboard %s (%d keys), trackpad %s, notice %v, no scrolling\n",
		name, g.Stage, g.Hud, g.Strip, g.Kbd, g.Keys, g.Pad, g.Toast)
	return nil
}

// touches sends one touch event with the fingers now down (pts: id -> position).
func touches(ctx context.Context, cdp *client, typ string, pts map[int][2]float64) error {
	list := make([]map[string]any, 0, len(pts))
	for id, p := range pts {
		list = append(list, map[string]any{"x": p[0], "y": p[1], "radiusX": 5, "radiusY": 5, "force": 1, "id": id})
	}
	_, err := cdp.call(ctx, "Input.dispatchTouchEvent", map[string]any{"type": typ, "touchPoints": list})
	return err
}

// padSlide puts n fingers on the trackpad around (x, y), slides them by (dx, dy) in steps and lifts them.
func padSlide(ctx context.Context, cdp *client, n int, x, y, dx, dy float64) error {
	_, err := padSlideTimed(ctx, cdp, n, x, y, dx, dy)
	return err
}

// padSlideTimed also returns how long the fingers were down at most when they were halfway: a finger that rests on a key for
// half a second before it slides is a drag, and a busy machine can make one of any slide.
func padSlideTimed(ctx context.Context, cdp *client, n int, x, y, dx, dy float64) (halfway time.Duration, err error) {
	t0 := time.Now()
	pts := map[int][2]float64{}
	for i := 0; i < n; i++ {
		pts[i+1] = [2]float64{x + float64(i)*30, y}
		if err := touches(ctx, cdp, "touchStart", pts); err != nil {
			return 0, err
		}
	}
	const steps = 8
	for s := 1; s <= steps; s++ {
		for i := 0; i < n; i++ {
			pts[i+1] = [2]float64{x + float64(i)*30 + dx*float64(s)/steps, y + dy*float64(s)/steps}
		}
		if err := touches(ctx, cdp, "touchMove", pts); err != nil {
			return 0, err
		}
		if s == steps/2 {
			halfway = time.Since(t0)
		}
		time.Sleep(16 * time.Millisecond)
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return 0, err
	}
	time.Sleep(150 * time.Millisecond)
	return halfway, nil
}

// padTap taps the trackpad with n fingers at once.
func padTap(ctx context.Context, cdp *client, n int, x, y float64) error {
	pts := map[int][2]float64{}
	for i := 0; i < n; i++ {
		pts[i+1] = [2]float64{x + float64(i)*30, y}
	}
	if err := touches(ctx, cdp, "touchStart", pts); err != nil {
		return err
	}
	time.Sleep(60 * time.Millisecond)
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return nil
}

// padKeyPoint returns the middle of the own keyboard's key with data-id id.
func padKeyPoint(ctx context.Context, cdp *client, id string) (float64, float64, error) {
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const b = document.querySelector('#nb-kbd button[data-id=%q]'); if (!b) return 'none';
	  const r = b.getBoundingClientRect(); return JSON.stringify({x: r.left + r.width / 2, y: r.top + r.height / 2}); })()`, id))
	if err != nil {
		return 0, 0, err
	}
	var p struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return 0, 0, fmt.Errorf("the own keyboard has no key %s (%s)", id, v)
	}
	return p.X, p.Y, nil
}

func tapPadKey(ctx context.Context, cdp *client, id string) error {
	x, y, err := padKeyPoint(ctx, cdp, id)
	if err != nil {
		return err
	}
	return tapAt(ctx, cdp, x, y)
}

func setFold(ctx context.Context, cdp *client, w, h, fold int) error {
	p := map[string]any{"width": w, "height": h, "deviceScaleFactor": 3, "mobile": true}
	if fold > 0 {
		p["displayFeature"] = map[string]any{"orientation": "horizontal", "offset": fold, "maskLength": 0}
	}
	_, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", p)
	return err
}

func runNotebook(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- notebook layout (Duo stage 2: video above, own keyboard and trackpad below)")
	if _, err := evaluate(ctx, cdp, `document.activeElement && document.activeElement.blur && document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)

	sizes := []struct{ w, h, fold int }{{816, 902, 451}, {951, 736, 368}, {382, 830, 415}}
	for i, s := range sizes {
		if err := setFold(ctx, cdp, s.w, s.h, s.fold); err != nil {
			return fmt.Errorf("Emulation.setDeviceMetricsOverride (displayFeature): %w", err)
		}
		want := []check{{fmt.Sprintf("[notebook] %dx%d folded at %d: the layout follows the two segments", s.w, s.h, s.fold),
			regexp.MustCompile(fmt.Sprintf(`^SELFTEST hud layout=notebook .*stage=%dx%d\+0 .*source=segments$`, s.w, s.fold))}}
		if i == 0 {
			want = append(want, check{"[notebook] switched on by the segments", regexp.MustCompile(`^SELFTEST notebook on source=segments$`)})
		}
		if err := expect(ctx, lines, want); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		name := fmt.Sprintf("%dx%d folded at %d", s.w, s.h, s.fold)
		g, err := notebookGeom(ctx, cdp, "Notice for the notebook layout check")
		if err != nil {
			return err
		}
		if err := checkNotebookGeom(g, name, float64(s.fold)); err != nil {
			return err
		}
		if err := flickSizeCheck(ctx, cdp, name); err != nil {
			return err
		}
		if err := padHomeRow(ctx, cdp, lines, name, fmt.Sprintf("%dx%d", s.w, s.h)); err != nil {
			return err
		}
		if hudShots != "" {
			if err := os.MkdirAll(hudShots, 0o700); err != nil {
				return err
			}
			if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("notebook-%dx%d.png", s.w, s.h))); err != nil {
				return err
			}
		}
		if i == 0 {
			if err := notebookInput(ctx, cdp, lines); err != nil {
				return err
			}
			if err := notebookSuggest(ctx, cdp, lines); err != nil {
				return err
			}
			if err := notebookJa(ctx, cdp, lines); err != nil {
				return err
			}
			if err := notebookFlick(ctx, cdp, lines); err != nil {
				return err
			}
			if err := notebookPhrase(ctx, cdp, lines); err != nil {
				return err
			}
			// swipe typing has to be chosen
			if err := setFace(ctx, cdp, "words"); err != nil {
				return err
			}
			if err := notebookSwipe(ctx, cdp, lines); err != nil {
				return err
			}
			if err := setFace(ctx, cdp, "pointer"); err != nil {
				return err
			}
		}
	}

	// Unfolded: back to the usual layout, nothing left held
	if err := setFold(ctx, cdp, 390, 844, 0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] unfolded: back to the usual layout", regexp.MustCompile(`^SELFTEST notebook off$`)}}); err != nil {
		return err
	}

	// The HUD switch splits the screen without segments (55 % for the video by default)
	if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] the HUD switch turned on", regexp.MustCompile(`^SELFTEST notebook switch=true$`)},
		{"[notebook] split by the switch", regexp.MustCompile(`^SELFTEST notebook on source=manual$`)},
	}); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	g, err := notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	if err := notebookManualFit(ctx, cdp, g); err != nil {
		return err
	}
	if err := flickSizeCheck(ctx, cdp, "390x844 with the HUD switch"); err != nil {
		return err
	}
	if err := padHomeRow(ctx, cdp, lines, "390x844 with the HUD switch", "390x844"); err != nil {
		return err
	}
	// one of two windows side by side on an unfolded screen, a window of 669 px, then back
	if err := setFold(ctx, cdp, 470, 736, 0); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := padHomeRow(ctx, cdp, lines, "470x736 (side by side) with the HUD switch", "470x736"); err != nil {
		return err
	}
	if err := setFold(ctx, cdp, 669, 869, 0); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := padHomeRow(ctx, cdp, lines, "669x869 with the HUD switch", "669x869"); err != nil {
		return err
	}
	if err := setFold(ctx, cdp, 390, 844, 0); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := notebookSafeArea(ctx, cdp); err != nil {
		return err
	}
	if err := notebookFace(ctx, cdp, lines); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] the HUD switch turned off", regexp.MustCompile(`^SELFTEST notebook switch=false$`)},
		{"[notebook] back to the usual layout", regexp.MustCompile(`^SELFTEST notebook off$`)},
	}); err != nil {
		return err
	}
	// The pages opened after this (the runs with faults) start as on a new device: their "Keyboard" button opens the
	// device's keyboard, not the own one used last here
	if _, err := evaluate(ctx, cdp, `localStorage.removeItem('y2-remote.keyboard.last'), 'ok'`); err != nil {
		return err
	}
	return runDiagSave(ctx, cdp, lines)
}

// DiagSecret is typed into the input field before "Save diagnostics"; selftest-chrome.sh checks that the gateway's
// diagnostics file does not contain it (the diagnostics keep the kinds of events, never the text).
const DiagSecret = "zq7diag"

// runDiagSave types DiagSecret (and a key), then presses "Save diagnostics" in the Status tab (added 2026-12-22).
func runDiagSave(ctx context.Context, cdp *client, lines <-chan string) error {
	if _, err := evaluate(ctx, cdp, `document.getElementById('sink').focus(), 'ok'`); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": DiagSecret}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[diag] the text was sent as TEXT", regexp.MustCompile(`^SELFTEST echo TEXT .*` + DiagSecret)}}); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	if err := openHudTab(ctx, cdp, "status"); err != nil {
		return err
	}
	// with the input field focused (the iOS keyboard open), pressing the button keeps the focus there (J-c: the view
	// is taken with the keyboard still open)
	if _, err := evaluate(ctx, cdp, `document.getElementById('diag-note').value = 'a note', document.getElementById('sink').focus(), 'ok'`); err != nil {
		return err
	}
	if err := tapElement(ctx, cdp, "diag-save"); err != nil {
		return err
	}
	if id, err := activeID(ctx, cdp); err != nil {
		return err
	} else if id != "sink" {
		return fmt.Errorf("[diag] \"Save diagnostics\" took the focus from the input field (now %q)", id)
	}
	fmt.Println("  ✔ [diag] \"Save diagnostics\" kept the focus in the input field (the iOS keyboard stays open)")
	if _, err := evaluate(ctx, cdp, `document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[diag] \"Save diagnostics\" kept the last events on the gateway", regexp.MustCompile(`^SELFTEST diag saved events=([1-9]|[12][0-9]|30)$`)}}); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `document.getElementById('diag-note').value`); err != nil || v != "" {
		return fmt.Errorf("[diag] the note is still in its field after it was saved: %q (%v)", v, err)
	}

	// Enter in its field saves, and no key of it goes to the host, also when Enter comes twice. Then the field is left. A
	// note that could not be saved stays, with the focus
	enter := func() error {
		for _, typ := range []string{"rawKeyDown", "keyUp"} {
			if _, err := cdp.call(ctx, "Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13}); err != nil {
				return err
			}
		}
		return nil
	}
	for _, c := range []struct{ name, before, want string }{
		{"could not be saved", `window.y2Fetch = window.fetch, window.fetch = () => Promise.reject(new Error('selftest'))`, "a note, still in it"},
		{"saved", `window.fetch = window.y2Fetch`, ", left"},
	} {
		if _, err := evaluate(ctx, cdp, c.before+`, document.getElementById('diag-note').value = 'a note', document.getElementById('diag-note').focus(), 'ok'`); err != nil {
			return err
		}
		drainLines(ctx, lines, 200*time.Millisecond)
		for range 2 {
			if err := enter(); err != nil {
				return err
			}
			time.Sleep(150 * time.Millisecond)
		}
		if err := noKeys(lines, "Enter twice in the note", 900*time.Millisecond); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('diag-note'); return e.value + ', ' + (document.activeElement === e ? 'still in it' : 'left'); })()`)
		if err != nil {
			return err
		}
		if fmt.Sprint(v) != c.want {
			return fmt.Errorf("[diag] Enter in the note (%s): %q, want %q", c.name, v, c.want)
		}
		fmt.Printf("  ✔ [diag] Enter twice in the note (%s): nothing for the host; %s\n", c.name, v)
	}

	// One save at a time, and the field is left after it only when the person did not go on there
	const press, touch = `$.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true })), $.dispatchEvent(new KeyboardEvent('keyup', { key: 'Enter', bubbles: true }))`,
		`$.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }))`
	const button = `document.getElementById('diag-save').click()`
	for _, c := range []struct{ name, start, during, after, want string }{
		{"with Enter, and Enter again before the answer", press, press, `0`, "1 saved, left"},
		{"with the button, and Enter before the answer", button, press, `0`, "1 saved, left"},
		{"with Enter, and the field touched before the answer", press, touch, `0`, "1 saved, still in it"},
		{"with the button, and the field touched after the answer", button, `0`, touch, "1 saved, still in it"},
	} {
		v, err := evaluateAwait(ctx, cdp, `(async () => { const $ = document.getElementById('diag-note'), wait = (ms) => new Promise((res) => setTimeout(res, ms));
		  const was = window.fetch; let n = 0, answer;
		  const answered = new Promise((res) => { answer = res; });
		  // (without a limit for the time of the answer it counts as 100)
		  window.fetch = async (...a) => { n += a[1].signal ? 1 : 100; await wait(300); const r = await was(...a); answer(); return r; };
		  try {
		    $.value = 'a note'; $.focus();
		    `+c.start+`; await wait(100);
		    `+c.during+`; await answered; await wait(150);
		    `+c.after+`; await wait(900);
		    return n + ($.value ? ' not' : '') + ' saved, ' + (document.activeElement === $ ? 'still in it' : 'left');
		  } finally { window.fetch = was; $.blur(); } })()`)
		if err != nil {
			return err
		}
		if fmt.Sprint(v) != c.want {
			return fmt.Errorf("[diag] the note saved %s: %q, want %q", c.name, v, c.want)
		}
		fmt.Printf("  ✔ [diag] the note saved %s: %s\n", c.name, v)
	}
	_, err := evaluate(ctx, cdp, `document.activeElement.blur(), 'ok'`)
	return err
}

// notebookInput checks what the bottom part sends (at the first size).
func notebookInput(ctx context.Context, cdp *client, lines <-chan string) error {
	// 1. A key: sent when the finger lifts
	if err := tapPadKey(ctx, cdp, "k-KeyA"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] the A key reached the mock (down)", keyEcho("KeyA", "down", "")},
		{"[notebook] the A key reached the mock (up)", keyEcho("KeyA", "up", "")},
	}); err != nil {
		return err
	}
	// 2. Ctrl (once), then C: Ctrl+C, and Ctrl is off again
	if err := tapPadKey(ctx, cdp, "m-ctrl"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] Ctrl tapped: once", regexp.MustCompile(`^SELFTEST notebook mod ctrl once$`)}}); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-KeyC"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] Ctrl+C reached the mock", keyEcho("KeyC", "down", "ctrl")}}); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	// The Ctrl left of A is the same modifier: tapped, both keys show it; after C both are off again
	both := `[...document.querySelectorAll('#nb-kbd button[data-id^=m-ctrl]')].map((b) => b.dataset.state).join()`
	bothCtrl := func(want string) error {
		v, err := evaluate(ctx, cdp, both)
		if err == nil && v != want {
			err = fmt.Errorf("[notebook] the two Ctrl keys show %q, want %q", v, want)
		}
		return err
	}
	if err := tapPadKey(ctx, cdp, "m-ctrl-a"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] the Ctrl left of A tapped: once", regexp.MustCompile(`^SELFTEST notebook mod ctrl once$`)}}); err != nil {
		return err
	}
	if err := bothCtrl("once,once"); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-KeyC"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] Ctrl+C with the Ctrl left of A reached the mock", keyEcho("KeyC", "down", "ctrl")}}); err != nil {
		return err
	}
	if err := bothCtrl("off,off"); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)

	// 3. G2: three fingers on the keyboard at once are a trackpad gesture (no keys); sliding them drags
	var pts [3][2]float64
	for i, id := range []string{"k-KeyS", "k-KeyD", "k-KeyF"} {
		x, y, err := padKeyPoint(ctx, cdp, id)
		if err != nil {
			return err
		}
		pts[i] = [2]float64{x, y}
	}
	down := map[int][2]float64{}
	for i := range pts {
		down[i+1] = pts[i]
		if err := touches(ctx, cdp, "touchStart", down); err != nil {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	for s := 1; s <= 8; s++ {
		for i := range pts {
			down[i+1] = [2]float64{pts[i][0] + float64(s)*8, pts[i][1] + float64(s)*3}
		}
		if err := touches(ctx, cdp, "touchMove", down); err != nil {
			return err
		}
		time.Sleep(16 * time.Millisecond)
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] three fingers on the keyboard became a gesture (G2)", regexp.MustCompile(`^SELFTEST notebook keyboard gesture fingers=3$`)},
		{"[notebook] the gesture dragged with the left button", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[left\]`)},
		{"[notebook] the drag moved the pointer", regexp.MustCompile(`^SELFTEST echo MOTION `)},
		{"[notebook] the drag released the button", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[\]`)},
	}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[notebook] the gesture's keys were not sent", regexp.MustCompile(`^SELFTEST echo KEY Key[SDF] `), 400*time.Millisecond); err != nil {
		return err
	}

	// 4. The trackpad: one finger moves the pointer by the slide
	g, err := notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	cx, cy := (g.Pad.L+g.Pad.R)/2-100, (g.Pad.T+g.Pad.B)/2
	x0 := g.X
	if err := padSlide(ctx, cdp, 1, cx, cy, 120, 0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] a slide on the trackpad moved the pointer", regexp.MustCompile(`^SELFTEST echo MOTION `)}}); err != nil {
		return err
	}
	g, err = notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	if g.X <= x0 {
		return fmt.Errorf("[notebook] sliding right did not move the pointer right (%.3f -> %.3f)", x0, g.X)
	}
	fmt.Printf("  ✔ [notebook] sliding right moved the pointer right (%.3f -> %.3f)\n", x0, g.X)
	// a tap is a left click, two fingers a right click
	if err := padTap(ctx, cdp, 1, cx, cy); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] a tap on the trackpad: left button", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[left\]`)},
		{"[notebook] a tap on the trackpad: released", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[\]`)},
	}); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond) // not a tap-then-drag
	if err := padTap(ctx, cdp, 2, cx, cy); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] a two-finger tap: right button", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[right\]`)}}); err != nil {
		return err
	}
	// two fingers sliding scroll
	time.Sleep(400 * time.Millisecond)
	if err := padSlide(ctx, cdp, 2, cx, cy-20, 0, 60); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notebook] a two-finger slide scrolled", regexp.MustCompile(`^SELFTEST echo WHEEL `)}}); err != nil {
		return err
	}

	// 5. The ⌨ key: the input field takes the focus (the iOS keyboard)
	if err := tapPadKey(ctx, cdp, "ios"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[notebook] the ⌨ key switched to the iOS keyboard", regexp.MustCompile(`^SELFTEST notebook ios keyboard$`)},
	}); err != nil {
		return err
	}
	id, err := activeID(ctx, cdp)
	if err != nil {
		return err
	}
	if id != "sink" {
		return errors.New("[notebook] the ⌨ key did not focus the input field: " + id)
	}
	if _, err := evaluate(ctx, cdp, `document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	return nil
}
