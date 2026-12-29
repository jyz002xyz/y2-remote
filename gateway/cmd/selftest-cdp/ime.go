package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Japanese input (added 2026-12-19): the input field position (option B), showing and clearing the composition text
// (option A), and the notice when the host input source was switched back (once per connection). Checked on a page
// like desktop Chrome (mouse). The mock helper is started with -ime-reverted and sends ime_reverted each time it
// receives committed text with the IBus method

type rect struct{ L, T, R, B float64 }

func (r rect) String() string { return fmt.Sprintf("(%.0f,%.0f)-(%.0f,%.0f)", r.L, r.T, r.R, r.B) }

func (r rect) overlaps(o rect) bool { return r.L < o.R && o.L < r.R && r.T < o.B && o.T < r.B }

// dist returns the distance from the point (x, y) to the rectangle (0 when inside)
func (r rect) dist(x, y float64) float64 {
	dx := math.Max(0, math.Max(r.L-x, x-r.R))
	dy := math.Max(0, math.Max(r.T-y, y-r.B))
	return math.Hypot(dx, dy)
}

type imeGeom struct {
	Anchor  [2]float64 `json:"anchor"`
	Sink    rect       `json:"sink"`
	Preedit *rect      `json:"preedit"`
	Hud     rect       `json:"hud"`
	Bounds  rect       `json:"bounds"`
	Toast   bool       `json:"toast"`
}

func (r *rect) UnmarshalJSON(b []byte) error {
	var v struct{ L, T, R, B float64 }
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*r = rect(v)
	return nil
}

func imeGeomNow(ctx context.Context, cdp *client) (imeGeom, error) {
	var g imeGeom
	v, err := evaluate(ctx, cdp, `window.__y2SelftestIme()`)
	if err != nil {
		return g, err
	}
	if err := json.Unmarshal([]byte(v), &g); err != nil {
		return g, fmt.Errorf("cannot get the input field position: %s", v)
	}
	pe := "none"
	if g.Preedit != nil {
		pe = g.Preedit.String()
	}
	fmt.Printf("  input field: anchor (%.0f,%.0f), field %s, composition text %s, HUD %s, bounds %s\n", g.Anchor[0], g.Anchor[1], g.Sink, pe, g.Hud, g.Bounds)
	return g, nil
}

// checkPlacement checks that the composition text box is visible, on screen, does not overlap the HUD, is at the same
// position as the input field, and is near the anchor point (within maxDist).
func checkPlacement(g imeGeom, name string, maxDist float64) error {
	p := g.Preedit
	if p == nil {
		return fmt.Errorf("%s: the composition text is not visible", name)
	}
	const tol = 0.5
	if p.L < g.Bounds.L-tol || p.T < g.Bounds.T-tol || p.R > g.Bounds.R+tol || p.B > g.Bounds.B+tol {
		return fmt.Errorf("%s: the composition text %s is outside the screen bounds %s", name, p, g.Bounds)
	}
	if p.overlaps(g.Hud) {
		return fmt.Errorf("%s: the composition text %s overlaps the HUD %s", name, p, g.Hud)
	}
	if g.Sink.overlaps(g.Hud) || g.Sink.T < g.Bounds.T-tol || g.Sink.B > g.Bounds.B+tol {
		return fmt.Errorf("%s: the input field %s overlaps the HUD %s or is off screen", name, g.Sink, g.Hud)
	}
	if math.Abs(g.Sink.T-p.T) > 1 {
		return fmt.Errorf("%s: the input field %s and the composition text %s are not at the same height", name, g.Sink, p)
	}
	if d := p.dist(g.Anchor[0], g.Anchor[1]); d > maxDist {
		return fmt.Errorf("%s: the composition text %s is %.0f px away from the anchor point (%.0f,%.0f)", name, p, d, g.Anchor[0], g.Anchor[1])
	}
	fmt.Printf("  ✔ %s\n", name)
	return nil
}

func mouseAt(ctx context.Context, cdp *client, typ string, x, y float64, buttons int) error {
	p := map[string]any{"type": typ, "x": x, "y": y, "buttons": buttons}
	if typ != "mouseMoved" {
		p["button"], p["clickCount"] = "left", 1
	} else if buttons != 0 {
		p["button"] = "left"
	}
	_, err := cdp.call(ctx, "Input.dispatchMouseEvent", p)
	return err
}

// clickVideo clicks the normalized video coordinates (nx, ny) with the mouse (focuses the input field and becomes the
// anchor point).
func clickVideo(ctx context.Context, cdp *client, nx, ny float64) error {
	x, y, err := videoPoint(ctx, cdp, nx, ny)
	if err != nil {
		return err
	}
	return clickAt(ctx, cdp, x, y)
}

func clickAt(ctx context.Context, cdp *client, x, y float64) error {
	for _, s := range []struct {
		typ string
		b   int
	}{{"mouseMoved", 0}, {"mousePressed", 1}, {"mouseReleased", 0}} {
		if err := mouseAt(ctx, cdp, s.typ, x, y, s.b); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
	}
	time.Sleep(120 * time.Millisecond)
	return nextFrames(ctx, cdp) // the page puts things in their place in requestAnimationFrame
}

// nextFrames waits until the page has drawn two frames. That can take seconds on a busy machine.
func nextFrames(ctx context.Context, cdp *client) error {
	_, err := evaluateAwait(ctx, cdp, `new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r('ok'))))`)
	return err
}

// dragGripMouse grabs the HUD grip with the mouse, moves it so that the grip's center ends at (x, y), and releases.
func dragGripMouse(ctx context.Context, cdp *client, x, y float64) error {
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := mouseAt(ctx, cdp, "mouseMoved", b.GripX, b.GripY, 0); err != nil {
		return err
	}
	if err := mouseAt(ctx, cdp, "mousePressed", b.GripX, b.GripY, 1); err != nil {
		return err
	}
	for i := 1; i <= 10; i++ {
		time.Sleep(20 * time.Millisecond)
		f := float64(i) / 10
		if err := mouseAt(ctx, cdp, "mouseMoved", b.GripX+(x-b.GripX)*f, b.GripY+(y-b.GripY)*f, 1); err != nil {
			return err
		}
	}
	if err := mouseAt(ctx, cdp, "mouseReleased", x, y, 0); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return nextFrames(ctx, cdp)
}

var (
	reCompose     = regexp.MustCompile(`^SELFTEST ime preedit len=4$`)
	rePreeditGone = regexp.MustCompile(`^SELFTEST ime preedit hidden$`)
	reNoticeShown = regexp.MustCompile(`^SELFTEST notice ime shown$`)
)

// compose puts "にほんご" (Japanese test input) into composition in the input field, checks that the composition text
// appeared, and returns the positions.
func compose(ctx context.Context, cdp *client, lines <-chan string, name string) (imeGeom, error) {
	if _, err := cdp.call(ctx, "Input.imeSetComposition", map[string]any{"text": "にほんご", "selectionStart": 4, "selectionEnd": 4}); err != nil {
		return imeGeom{}, err
	}
	if err := expect(ctx, lines, []check{{name + ": showed the composition text (4 characters)", reCompose}}); err != nil {
		return imeGeom{}, err
	}
	if err := nextFrames(ctx, cdp); err != nil {
		return imeGeom{}, err
	}
	return imeGeomNow(ctx, cdp)
}

// commit commits the composition and checks that the composition text disappeared and the committed text reached the
// mock.
func commit(ctx context.Context, cdp *client, lines <-chan string, name string) error {
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "日本語"}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{name + ": committing cleared the composition text", rePreeditGone},
		{name + ": the committed text reached the mock", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本語"`)},
	}); err != nil {
		return err
	}
	g, err := imeGeomNow(ctx, cdp)
	if err != nil {
		return err
	}
	if g.Preedit != nil {
		return fmt.Errorf("%s: the composition text is still visible after committing", name)
	}
	return nil
}

func runIME(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- Japanese input (input field position, composition text, notice)")
	// The notice appears once per connection: make a new connection with "Reconnect" (the text method goes back to
	// IBus) and commit twice
	if _, err := evaluate(ctx, cdp, `document.getElementById('reconnect').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[Japanese] reconnected", regexp.MustCompile(`^SELFTEST state=connected$`)},
		{"[Japanese] back to the IBus method on the new connection", regexp.MustCompile(`^SELFTEST text_method ibus `)},
		{"[Japanese] the input channel opened", regexp.MustCompile(`^SELFTEST channel open input$`)},
	}); err != nil {
		return err
	}
	// On the new connection the page's self-test (runSelftest) runs again: committed text with the IBus method (the
	// notice appears once here), a switch to the clipboard method, and the cursor drawing round trip (synthetic mouse
	// moves). Wait for it to finish before starting
	if err := expect(ctx, lines, []check{
		{"[Japanese] received video", regexp.MustCompile(`^SELFTEST fps=([1-9][0-9]*\.[0-9]) .*size=1280x720`)},
		{"[notice] on the new connection, showed the notice when the host input source was switched back", reNoticeShown},
		{"[Japanese] the page's self-test switched to the clipboard method", regexp.MustCompile(`^SELFTEST text_method clipboard `)},
		{"[Japanese] the page's self-test finished the cursor round trip", regexp.MustCompile(`^SELFTEST cursor restored `)},
	}); err != nil {
		return err
	}
	shownAt := time.Now()
	if g, err := imeGeomNow(ctx, cdp); err != nil {
		return err
	} else if !g.Toast {
		return fmt.Errorf("[notice] the notice is not visible")
	}
	// Back to the IBus method (the mock returns ime_reverted only for committed text with the IBus method)
	if _, err := evaluate(ctx, cdp, `document.getElementById('tm-toggle').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[Japanese] back to the IBus method", regexp.MustCompile(`^SELFTEST text_method ibus `)}}); err != nil {
		return err
	}

	// The text goes next to the host cursor: from here on it must move only with our own mouse
	if err := pressMockKey(ctx, cdp, holdCursorKey, 133); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[Japanese] the mock keeps its cursor still", regexp.MustCompile(`^SELFTEST echo KEY ` + holdCursorKey + ` up `)}}); err != nil {
		return err
	}
	if err := nextFrames(ctx, cdp); err != nil {
		return err
	}

	// 1. 1x zoom: the composition text appears below the clicked position and disappears on commit
	if err := clickVideo(ctx, cdp, 0.3, 0.4); err != nil {
		return err
	}
	g, err := compose(ctx, cdp, lines, "[Japanese] 1x")
	if err != nil {
		return err
	}
	if err := checkPlacement(g, "[Japanese] 1x: appeared near the clicked position, on screen and without overlapping the HUD", 12); err != nil {
		return err
	}
	if g.Preedit.T < g.Anchor[1] {
		return fmt.Errorf("[Japanese] 1x: appeared above the anchor point although there was room below")
	}
	if err := commit(ctx, cdp, lines, "[Japanese] 1x"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[notice] not shown the second time on the same connection", regexp.MustCompile(`^SELFTEST notice ime ignored$`)}}); err != nil {
		return err
	}

	// 2. Zoomed (2x, view moved to the bottom right): appears near the clicked position on the zoomed video. The
	//    second notice on the same connection is not shown
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestView(2, -200, -150)`); err != nil {
		return err
	}
	if err := nextFrames(ctx, cdp); err != nil {
		return err
	}
	if err := clickVideo(ctx, cdp, 0.45, 0.5); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[Japanese] zoomed"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[Japanese] zoomed: appeared near the clicked position on the zoomed video", 12); err != nil {
		return err
	}
	if err := commit(ctx, cdp, lines, "[Japanese] zoomed"); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestView(1, 0, 0)`); err != nil {
		return err
	}

	// 3. Move the HUD to the middle of the screen and click just above it: showing the text below would overlap the
	//    HUD, so it goes above
	b, err := hudBoxNow(ctx, cdp)
	if err != nil {
		return err
	}
	if err := dragGripMouse(ctx, cdp, b.W/2, b.H/2); err != nil {
		return err
	}
	if b, err = hudBoxNow(ctx, cdp); err != nil {
		return err
	}
	if b.Layout != "free" {
		return fmt.Errorf("[Japanese] could not move the HUD (%s)", b.Layout)
	}
	if err := clickAt(ctx, cdp, b.L+20, b.T-4); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[Japanese] after moving the HUD"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[Japanese] after moving the HUD: appeared without overlapping the HUD", 12); err != nil {
		return err
	}
	if g.Preedit.B > g.Anchor[1] {
		return fmt.Errorf("[Japanese] after moving the HUD: below would overlap the HUD, but it did not appear above the anchor point")
	}
	fmt.Println("  ✔ [Japanese] after moving the HUD: below would overlap the HUD, so it appeared above the anchor point")
	if err := commit(ctx, cdp, lines, "[Japanese] after moving the HUD"); err != nil {
		return err
	}
	// Moving the HUD over the text during composition does not require repositioning the box (outside the HUD).
	// Reset the HUD position to automatic
	if _, err := evaluate(ctx, cdp, `document.getElementById('hud-reset').click(), 'ok'`); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)

	// 4. Click the bottom right corner of the screen: the text does not go off screen
	if err := clickVideo(ctx, cdp, 0.995, 0.995); err != nil {
		return err
	}
	if g, err = compose(ctx, cdp, lines, "[Japanese] bottom right corner"); err != nil {
		return err
	}
	if err := checkPlacement(g, "[Japanese] bottom right corner: stays on screen and does not overlap the HUD", 200); err != nil {
		return err
	}
	if err := commit(ctx, cdp, lines, "[Japanese] bottom right corner"); err != nil {
		return err
	}

	// The notice disappears after a few seconds (query the display state; lines may be consumed by the checks above)
	for {
		v, err := evaluate(ctx, cdp, `document.getElementById('toast').hidden`)
		if err != nil {
			return err
		}
		if v == "true" {
			break
		}
		if time.Since(shownAt) > 10*time.Second {
			return fmt.Errorf("[notice] still shown after 10 seconds")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// Measure how long it was shown with the page's clock (shownAt is taken after waiting for the following steps, so
	// it reads shorter than reality on a slow machine)
	v, err := evaluate(ctx, cdp, `String(Math.round(performance.now() - Number(document.getElementById('toast').dataset.shownAt)))`)
	if err != nil {
		return err
	}
	ms, err := strconv.Atoi(v)
	if err != nil {
		return fmt.Errorf("[notice] cannot read how long it was shown: %q", v)
	}
	if ms < 3000 {
		return fmt.Errorf("[notice] disappeared at once (%.1f s)", float64(ms)/1000)
	} else {
		fmt.Printf("  ✔ [notice] disappeared after a few seconds (by the page's clock, within about %.0f s of being shown)\n", float64(ms)/1000)
	}
	return expectNone(ctx, lines, "[notice] not shown again on the same connection", reNoticeShown, 300*time.Millisecond)
}

// runIdle checks the idle disconnect (the gateway is started with a short -idle-timeout). Input is pointer moves
// only:
//  1. A warning (with the time left) appears
//  2. Moving the mouse during the warning clears it (the time is extended)
//  3. Without activity, the warning appears again and the client is disconnected. It does not reconnect by itself
//
// With idleNoInput (-idle-no-input), step 2 is skipped and no input is sent at all (for checking with the real
// helper-linux). The texts on the page are checked in the language the page shows (English or Japanese)
func runIdle(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- idle disconnect")
	lang, err := pageLang(ctx, cdp)
	if err != nil {
		return err
	}
	reWarnText, err := uiPattern(lang, "No activity: disconnecting in {seconds} s (any input keeps the connection)")
	if err != nil {
		return err
	}
	reGoneText, err := uiPattern(lang, `Disconnected because there was no activity ("Reconnect" logs in again with your passkey)`)
	if err != nil {
		return err
	}
	reWarn := regexp.MustCompile(`^SELFTEST idle warning remaining=[1-9][0-9]*$`)
	if err := expect(ctx, lines, []check{{"[idle] showed a warning before disconnecting (with the time left)", reWarn}}); err != nil {
		return err
	}
	shown, err := evaluate(ctx, cdp, `(() => { const e = document.getElementById('idle-warn'); return e.hidden ? 'hidden' : e.textContent; })()`)
	if err != nil {
		return err
	}
	fmt.Println("  warning shown: " + shown)
	if shown == "hidden" || !reWarnText.MatchString(shown) {
		return fmt.Errorf("[idle] the warning is not visible (expected in %s: %s): %s", lang, reWarnText, shown)
	}
	t0 := time.Now()
	final := []check{{"[idle] disconnected", regexp.MustCompile(`^SELFTEST idle disconnected$`)}}
	if !idleNoInput {
		x, y, err := videoPoint(ctx, cdp, 0.5, 0.5)
		if err != nil {
			return err
		}
		if err := mouseAt(ctx, cdp, "mouseMoved", x, y, 0); err != nil {
			return err
		}
		if err := mouseAt(ctx, cdp, "mouseMoved", x+10, y+5, 0); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[idle] moving the mouse during the warning cleared it", regexp.MustCompile(`^SELFTEST idle cleared$`)}}); err != nil {
			return err
		}
		t0 = time.Now()
		final = append([]check{{"[idle] without activity, showed the warning again", reWarn}}, final...)
	}
	if err := expect(ctx, lines, final); err != nil {
		return err
	}
	fmt.Printf("  %.1f s from the %s to the disconnect\n", time.Since(t0).Seconds(), map[bool]string{true: "warning", false: "mouse move"}[idleNoInput])
	status, err := evaluate(ctx, cdp, `document.getElementById('st-conn').textContent`)
	if err != nil {
		return err
	}
	fmt.Println("  connection status shown: " + status)
	if !reGoneText.MatchString(status) {
		return fmt.Errorf("[idle] the disconnect reason is not shown (expected in %s: %s): %s", lang, reGoneText, status)
	}
	fmt.Printf("  ✔ [idle] the warning and the disconnect reason were shown in %s\n", lang)
	if err := expectNone(ctx, lines, "[idle] does not reconnect by itself", regexp.MustCompile(`^SELFTEST (state=connecting|state=connected|channel open)`), 4*time.Second); err != nil {
		return err
	}
	// The login session ended with the idle disconnect (even with the second secret, /api/session is not
	// authenticated), and "Reconnect" goes back to the login page
	auth, err := evaluateAwait(ctx, cdp, `fetch('/api/session', { headers: window.Y2Session.headers() }).then((r) => r.json()).then((j) => String(j.authenticated))`)
	if err != nil {
		return err
	}
	if auth != "false" {
		return fmt.Errorf("[idle] the login session is still valid after the idle disconnect (authenticated=%s)", auth)
	}
	fmt.Println("  ✔ [idle] the login session was ended")
	if _, err := evaluate(ctx, cdp, `document.getElementById('reconnect').click()`); err != nil {
		return err
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		title, err := evaluate(ctx, cdp, `location.pathname + ' ' + (document.getElementById('login-btn') ? 'login' : '')`)
		if err == nil && strings.HasSuffix(title, " login") {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("[idle] \"Reconnect\" did not go back to the login page (%s)", title)
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("  ✔ [idle] \"Reconnect\" went back to the login page")
	return nil
}
