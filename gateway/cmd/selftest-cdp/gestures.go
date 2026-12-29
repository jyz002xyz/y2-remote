package main

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

// The gesture settings ("Gestures…" in the Settings tab; added 2026-12-26), in two parts. runGestureSave chooses
// something in the panel, then changes the kept settings behind the page's back, as another browser would. The checks
// after it reconnect; runGestureUse then finds the other browser's choice in the panel and tries the gestures.

// setGesture chooses value in the list for a setting, as a tap in the list does, and waits until it is saved.
func setGesture(ctx context.Context, cdp *client, lines <-chan string, name, value string) error {
	return setGestureFor(ctx, cdp, lines, "linux", name, value)
}

// setGestureFor is setGesture with the host's OS, for which the choice has to be saved.
func setGestureFor(ctx context.Context, cdp *client, lines <-chan string, os, name, value string) error {
	got, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.querySelector('#tab-gestures select[data-gest=%s]');
	  if (s.disabled) return 'disabled';
	  s.value = '%s'; s.dispatchEvent(new Event('change')); return s.value; })()`, name, value))
	if err != nil {
		return err
	}
	if got != value {
		return fmt.Errorf("[gestures] %s: cannot choose %q (%s)", name, value, got)
	}
	return expect(ctx, lines, []check{{"[gestures] " + name + " = " + value + " was saved", regexp.MustCompile(`^SELFTEST gestures save ` + os + ` 200$`)}})
}

// keptGestures returns what the gateway keeps for this passkey.
func keptGestures(ctx context.Context, cdp *client) (string, error) {
	return evaluateAwait(ctx, cdp, `fetch('/api/prefs', {headers: window.Y2Session.headers()}).then((r) => r.json()).then((j) => JSON.stringify(j.prefs))`)
}

func wantKept(ctx context.Context, cdp *client, want string) error {
	got, err := keptGestures(ctx, cdp)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("[gestures] the gateway keeps %s, want %s", got, want)
	}
	fmt.Println("  ✔ [gestures] the gateway keeps", got)
	return nil
}

func runGestureSave(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- gesture settings")
	if err := wantKept(ctx, cdp, `{}`); err != nil {
		return err
	}
	if err := setGesture(ctx, cdp, lines, "swipe_up", "none"); err != nil {
		return err
	}
	if err := wantKept(ctx, cdp, `{"linux":{"swipe_up":"none"}}`); err != nil {
		return err
	}
	// Another browser chooses more, and something for another OS
	got, err := evaluateAwait(ctx, cdp, `(async () => { for (const b of [{platform: 'linux', prefs: {swipe_up: 'none', swipe_left: 'right'}}, {platform: 'macos', prefs: {tap3: 'none'}}]) {
	  const r = await fetch('/api/prefs', {method: 'POST', headers: window.Y2Session.headers({'Content-Type': 'application/json'}), body: JSON.stringify(b)});
	  if (!r.ok) return 'status ' + r.status; }
	  return 'ok'; })()`)
	if err != nil {
		return err
	}
	if got != "ok" {
		return fmt.Errorf("[gestures] saving as another browser: %s", got)
	}
	return nil
}

func runGestureUse(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- gesture settings after reconnecting")
	got, err := evaluate(ctx, cdp, `[...document.querySelectorAll('#tab-gestures select')].map((s) => s.dataset.gest + '=' + s.value).join(' ')`)
	if err != nil {
		return err
	}
	const want = "long_press=right tap3=middle swipe_left=right swipe_right=next_desktop swipe_up=none swipe_down=none pointer=1 scroll=1 scroll_direction=host"
	if got != want {
		return fmt.Errorf("[gestures] after reconnecting the panel shows %s, want %s", got, want)
	}
	fmt.Println("  ✔ [gestures] reconnecting took the settings another browser saved:", got)

	pt := func(nx, ny float64) [2]float64 {
		x, y, err := videoPoint(ctx, cdp, nx, ny)
		if err != nil {
			return [2]float64{-1, -1}
		}
		return [2]float64{x, y}
	}
	// On the video: the three-finger tap as a shortcut, and scrolling the other way
	if err := setGesture(ctx, cdp, lines, "tap3", "next_desktop"); err != nil {
		return err
	}
	if err := setGesture(ctx, cdp, lines, "scroll_direction", "reversed"); err != nil {
		return err
	}
	if err := gesture(ctx, cdp, [][2]float64{pt(0.1, 0.7), pt(0.3, 0.7), pt(0.2, 0.7)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gestures] three-finger tap on the video: Super+PageDown (press)", regexp.MustCompile(`^SELFTEST echo KEY PageDown down `)},
		{"[gestures] three-finger tap on the video: Super+PageDown (release)", keyEcho("MetaLeft", "up", "")},
	}); err != nil {
		return err
	}
	a, b := pt(0.15, 0.95), pt(0.35, 0.95)
	if err := gesture(ctx, cdp, [][2]float64{a, b}, 0, -(a[1] - pt(0.15, 0.65)[1]), 1, 12); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gestures] two fingers up, reversed: an upward scroll (dy < 0) arrived", regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ x=\S+ y=\S+ delta=\(0,-[1-9][0-9]*\)`)},
	}); err != nil {
		return err
	}

	// On the trackpad: a swipe set to a click, one set to nothing, and the pointer three times as fast
	if _, err := evaluate(ctx, cdp, `(() => { const s = document.getElementById('nb-gain'); s.value = 'pad'; s.dispatchEvent(new Event('change'));
		document.getElementById('nb-on').click(); return 'ok'; })()`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[gestures] the notebook layout is on", regexp.MustCompile(`^SELFTEST notebook on source=manual$`)}}); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	padAt := func() (x, y float64, err error) {
		g, err := notebookGeom(ctx, cdp, "")
		if err != nil {
			return 0, 0, err
		}
		if g.Pad == nil {
			return 0, 0, fmt.Errorf("[gestures] no trackpad: %+v", g)
		}
		return (g.Pad.L+g.Pad.R)/2 - 45, (g.Pad.T + g.Pad.B) / 2, nil
	}
	x, y, err := padAt()
	if err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 4, x, y, -60, 0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gestures] four fingers left, set to a right click (press)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=\S+ y=\S+ buttons=\[right\]`)},
		{"[gestures] four fingers left, set to a right click (release)", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=\S+ y=\S+ buttons=\[\]`)},
	}); err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 4, x, y+25, 0, -50); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[gestures] four fingers up, set to nothing, was recognized", regexp.MustCompile(`^SELFTEST gesture none$`)}}); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[gestures] four fingers up sends nothing", regexp.MustCompile(`^SELFTEST sent input`), 300*time.Millisecond); err != nil {
		return err
	}
	// The overview is Super alone: with Super locked it is released, and the keyboard shows that
	if err := setGesture(ctx, cdp, lines, "swipe_up", "overview"); err != nil {
		return err
	}
	mx, my, err := padKeyPoint(ctx, cdp, "m-meta")
	if err != nil {
		return err
	}
	if err := doubleTap(ctx, cdp, [2]float64{mx, my}, [2]float64{mx, my}); err != nil {
		return err
	}
	super := func(want string) error {
		got, err := evaluate(ctx, cdp, `document.querySelector('#nb-kbd button[data-id=m-meta]').dataset.state`)
		if err == nil && got != want {
			err = fmt.Errorf("[gestures] Super is shown as %q, not %q", got, want)
		}
		return err
	}
	if err := super("locked"); err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 4, x, y+25, 0, -50); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[gestures] four fingers up with Super locked: released", keyEcho("MetaLeft", "up", "")}}); err != nil {
		return err
	}
	if err := super("off"); err != nil {
		return err
	}
	if err := setGesture(ctx, cdp, lines, "swipe_up", "none"); err != nil {
		return err
	}
	// moved returns how far the pointer goes to the right when a finger slides there (from the same place each time)
	moved := func() (float64, error) {
		for range 8 { // to the left edge
			if err := padSlide(ctx, cdp, 1, x+100, y, -200, 0); err != nil {
				return 0, err
			}
		}
		g0, err := notebookGeom(ctx, cdp, "")
		if err != nil {
			return 0, err
		}
		if g0.X != 0 {
			return 0, fmt.Errorf("[gestures] the pointer is at %.3f, not at the left edge", g0.X)
		}
		if err := padSlide(ctx, cdp, 1, x, y, 60, 0); err != nil {
			return 0, err
		}
		g1, err := notebookGeom(ctx, cdp, "")
		return g1.X, err
	}
	d1, err := moved()
	if err != nil {
		return err
	}
	if err := setGesture(ctx, cdp, lines, "pointer", "3"); err != nil {
		return err
	}
	d3, err := moved()
	if err != nil {
		return err
	}
	if d1 <= 0 || d3 < 2.7*d1 || d3 > 3.3*d1 {
		return fmt.Errorf("[gestures] the pointer went %.4f of the screen at 1x and %.4f at 3x", d1, d3)
	}
	fmt.Printf("  ✔ [gestures] the pointer went %.3f of the screen at 1x and %.3f at 3x\n", d1, d3)
	if err := wantKept(ctx, cdp, `{"linux":{"pointer_narrow":"3","scroll_direction":"reversed","swipe_left":"right","swipe_up":"none","tap3":"next_desktop"},"macos":{"tap3":"none"}}`); err != nil {
		return err
	}

	// Back to the defaults (this OS only), and the usual layout
	if _, err := evaluate(ctx, cdp, `document.getElementById('gest-reset').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[gestures] \"Back to the defaults\" was saved", regexp.MustCompile(`^SELFTEST gestures save linux 200$`)}}); err != nil {
		return err
	}
	if err := wantKept(ctx, cdp, `{"macos":{"tap3":"none"}}`); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click(), localStorage.removeItem('y2-remote.keyboard.last'), localStorage.removeItem('y2-remote.notebook.gain'), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[gestures] back to the usual layout", regexp.MustCompile(`^SELFTEST notebook off$`)}}); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := gesture(ctx, cdp, [][2]float64{pt(0.1, 0.7), pt(0.3, 0.7), pt(0.2, 0.7)}, 0, 0, 1, 1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[gestures] with the defaults, the three-finger tap is a middle click again", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=0\.200 y=0\.700 buttons=\[middle\]`)},
	}); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
