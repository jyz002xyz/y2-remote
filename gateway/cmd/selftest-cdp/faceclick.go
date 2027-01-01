package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

var (
	rightEcho = regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[right\]`)
	freeEcho  = regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[\]`)
)

// clickBar returns the middle of a button on the trackpad under the keys (1 left, 2 right, 0 back to typing), and
// whether the buttons are shown.
func clickBar(ctx context.Context, cdp *client, b int) (at [2]float64, shown bool, err error) {
	v, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const e = document.querySelector('#nb-click button[data-b="%d"]'), r = e.getBoundingClientRect(), p = document.getElementById('nb-pad').getBoundingClientRect();
	  return JSON.stringify({ x: r.left + r.width / 2, y: r.top + r.height / 2, h: r.height, shown: !document.getElementById('nb-click').hidden, inside: r.bottom <= p.bottom + 1 && r.right <= p.right + 1 }); })()`, b))
	if err != nil {
		return at, false, err
	}
	var p struct {
		X, Y, H       float64
		Shown, Inside bool
	}
	if err := json.Unmarshal([]byte(v), &p); err != nil {
		return at, false, err
	}
	if p.Shown && (!p.Inside || p.H < 40) {
		return at, true, fmt.Errorf("[face] the button %d is %.0f px high, inside the trackpad: %v", b, p.H, p.Inside)
	}
	return [2]float64{p.X, p.Y}, p.Shown, nil
}

func wantClickBar(ctx context.Context, cdp *client, b int, what string, want bool) ([2]float64, error) {
	at, shown, err := clickBar(ctx, cdp, b)
	if err == nil && shown != want {
		err = fmt.Errorf("[face] %s: the mouse buttons are shown: %v", what, shown)
	}
	return at, err
}

// expectBefore waits for a line that matches want, with none that matches never before it.
func expectBefore(ctx context.Context, lines <-chan string, name string, want, never *regexp.Regexp) error {
	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", name, ctx.Err())
		case l := <-lines:
			fmt.Println(l)
			if never.MatchString(l) {
				return fmt.Errorf("%s was expected, but something was sent: %s", name, l)
			}
			if want.MatchString(l) {
				fmt.Printf("  ✔ %s\n", name)
				return nil
			}
		}
	}
}

// faceClicks checks every kind of click after a slide on the keys, with the trackpad below them as low as it is by
// default, and that typing goes on after each.
func faceClicks(ctx context.Context, cdp *client, lines <-chan string, set func(id, v string) error) error {
	tx, ty, err := padKeyPoint(ctx, cdp, "k-KeyT")
	if err != nil {
		return err
	}
	// inTime does something again that took longer than the page allows for it, which says nothing about the page
	inTime := func(what string, limit time.Duration, do func() (time.Duration, error)) error {
		for try := 1; ; try++ {
			took, err := do()
			if err != nil || took < limit {
				return err
			}
			if try == 4 {
				return fmt.Errorf("[face] this machine is too busy: %s took %v, %d times", what, took.Round(time.Millisecond), try)
			}
			fmt.Printf("  (%s took %v on this busy machine: once more)\n", what, took.Round(time.Millisecond))
			time.Sleep(600 * time.Millisecond)
			drainLines(ctx, lines, 100*time.Millisecond)
		}
	}
	const holdLimit, againLimit = 450 * time.Millisecond, 320 * time.Millisecond // LONG_MS and AGAIN_MS of the page are 500 and 350
	slide := func() error {
		return inTime("the start of a slide", holdLimit, func() (time.Duration, error) { return padSlideTimed(ctx, cdp, 1, tx, ty, 60, 20) })
	}
	// rest slides finger 1 by 64 px and leaves it on the keys
	rest := func() error {
		return inTime("the start of a slide", holdLimit, func() (halfway time.Duration, err error) {
			t0 := time.Now()
			if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {tx, ty}}); err != nil {
				return 0, err
			}
			for i := 1; i <= 8; i++ {
				if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {tx + 8*float64(i), ty}}); err != nil {
					return 0, err
				}
				if i == 4 {
					halfway = time.Since(t0)
				}
				time.Sleep(20 * time.Millisecond)
			}
			if halfway >= holdLimit {
				err = touches(ctx, cdp, "touchEnd", map[int][2]float64{})
			}
			return halfway, err
		})
	}
	typeT := func(what string) error {
		if err := tapPadKey(ctx, cdp, "k-KeyT"); err != nil {
			return err
		}
		return expect(ctx, lines, []check{{"[face] " + what + ": T is a key", keyEcho("KeyT", "down", "")}})
	}
	bar := func(b int, what string) error {
		at, err := wantClickBar(ctx, cdp, b, what, true)
		if err != nil {
			return err
		}
		return tapAt(ctx, cdp, at[0], at[1])
	}
	time.Sleep(500 * time.Millisecond)
	drainLines(ctx, lines, 100*time.Millisecond)

	// A double click, and a neighbouring key right after a click, which is a key
	if err := inTime("the time between two taps", againLimit, func() (between time.Duration, err error) {
		if err := slide(); err != nil {
			return 0, err
		}
		var lifted time.Time
		for i := range 2 {
			if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {tx, ty}}); err != nil {
				return 0, err
			}
			if i == 1 {
				between = time.Since(lifted)
			}
			time.Sleep(60 * time.Millisecond)
			lifted = time.Now()
			if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
				return 0, err
			}
			time.Sleep(100 * time.Millisecond)
		}
		return between, nil
	}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a tap after a slide clicks", leftEcho}, {"[face] and it is up again", freeEcho},
		{"[face] another one at once at the same place: a double click", leftEcho}, {"[face] and it is up again", freeEcho}}); err != nil {
		return err
	}
	if err := typeT("after a double click"); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	if err := slide(); err != nil {
		return err
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	if err := padTap(ctx, cdp, 1, tx, ty); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-KeyY"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a click", leftEcho}, {"[face] and right after it, the key beside is a key", keyEcho("KeyY", "down", "")}}); err != nil {
		return err
	}

	// The time runs out: it shows, and the keys type
	if err := slide(); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] the time is up, and the keys show that they type", regexp.MustCompile(`^SELFTEST notebook keys-again`)}}); err != nil {
		return err
	}
	if err := typeT("after the time is up"); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)

	// The right button below the keys
	if err := slide(); err != nil {
		return err
	}
	if err := bar(2, "after a slide"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] the right button under the keys", rightEcho}, {"[face] and it is up again", freeEcho}}); err != nil {
		return err
	}
	if _, err := wantClickBar(ctx, cdp, 1, "after a right click", true); err != nil {
		return err
	}
	if err := typeT("after a right click"); err != nil {
		return err
	}
	if _, err := wantClickBar(ctx, cdp, 1, "after typing", false); err != nil {
		return err
	}

	// Back to typing at once
	if err := slide(); err != nil {
		return err
	}
	at, err := wantClickBar(ctx, cdp, 0, "after a slide", true)
	if err != nil {
		return err
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	if err := tapAt(ctx, cdp, at[0], at[1]); err != nil {
		return err
	}
	// a second tap there, where the trackpad is now: for a moment it does nothing
	if err := tapAt(ctx, cdp, at[0], at[1]); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[face] ⌨ sends nothing, and a tap right after it on the trackpad neither", regexp.MustCompile(`^SELFTEST echo (BUTTON|KEY) `), 200*time.Millisecond); err != nil {
		return err
	}
	if err := typeT("after ⌨"); err != nil {
		return err
	}

	// The left button held, and another finger that slides on the keys: a drag
	if err := slide(); err != nil {
		return err
	}
	if at, err = wantClickBar(ctx, cdp, 1, "after a slide", true); err != nil {
		return err
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: at}); err != nil {
		return err
	}
	for i := 0; i <= 6; i++ {
		typ := "touchMove"
		if i == 0 {
			typ = "touchStart"
		}
		if err := touches(ctx, cdp, typ, map[int][2]float64{1: at, 2: {tx + 12*float64(i), ty}}); err != nil {
			return err
		}
		time.Sleep(16 * time.Millisecond)
	}
	if err := expect(ctx, lines, []check{{"[face] the left button under the keys is held", leftEcho}, {"[face] a slide on the keys moves the pointer with it", motionEcho}}); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {tx + 72, ty}}); err != nil { // the one that lifts
		return err
	}
	if err := expectNone(ctx, lines, "[face] the sliding finger lifts: the button stays down", freeEcho, 200*time.Millisecond); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] the button is let go", freeEcho}}); err != nil {
		return err
	}
	if err := typeT("after a drag with the button"); err != nil {
		return err
	}

	// While one finger rests after its slide, another one taps
	time.Sleep(400 * time.Millisecond)
	if err := rest(); err != nil {
		return err
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	second := [2]float64{tx - 80, ty + 20}
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {tx + 64, ty}, 2: second}); err != nil {
		return err
	}
	time.Sleep(60 * time.Millisecond)
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: second}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a tap beside the finger that slid: left button", leftEcho}, {"[face] and it is up again", freeEcho}}); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	if err := typeT("after a tap beside the finger"); err != nil {
		return err
	}

	// Until ⌨ is pressed
	if err := set("nb-after", "stay"); err != nil {
		return err
	}
	if err := slide(); err != nil {
		return err
	}
	time.Sleep(3 * time.Second)
	drainLines(ctx, lines, 100*time.Millisecond)
	for _, dx := range []float64{0, -90} {
		if err := padTap(ctx, cdp, 1, tx+dx, ty); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{fmt.Sprintf("[face] kept on: a tap at %+.0f px clicks", dx), leftEcho}, {"[face] and it is up again", freeEcho}}); err != nil {
			return err
		}
	}
	if err := bar(0, "kept on"); err != nil {
		return err
	}
	if err := typeT("kept on, after ⌨"); err != nil {
		return err
	}
	// Where the trackpad is too low for ⌨, nothing could end it: then it ends by itself, after the usual time
	low := func(on bool) error {
		js := `document.getElementById('nb-pad').style.removeProperty('max-height')`
		if on {
			js = `document.getElementById('nb-pad').style.setProperty('max-height', '24px', 'important')`
		}
		_, err := evaluate(ctx, cdp, js+`, 'ok'`)
		return err
	}
	pale := func(what string, want bool) error {
		if _, err := wantClickBar(ctx, cdp, 1, what, want); err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `String(document.getElementById('nb-kbd').classList.contains('as-pad'))`)
		if err == nil && v != fmt.Sprint(want) {
			err = fmt.Errorf("[face] %s: the keys look as if a tap on them clicked: %s", what, v)
		}
		return err
	}
	keysAgain := regexp.MustCompile(`^SELFTEST notebook keys-again`)
	for _, c := range []struct {
		when           string
		before, layout bool // low before the slide; the layout runs before anything is touched
	}{{"which got low, and nothing noticed it yet", false, false}, {"which got low", false, true}, {"which was low before the slide", true, false}} {
		what := "kept on, with a trackpad " + c.when
		if c.before {
			if err := low(true); err != nil {
				return err
			}
			time.Sleep(400 * time.Millisecond)
		}
		if err := slide(); err != nil {
			return err
		}
		if c.before {
			if err := expect(ctx, lines, []check{{"[face] " + what + ": the time is up", keysAgain}}); err != nil {
				return err
			}
		} else {
			if err := pale(what+", before that", true); err != nil {
				return err
			}
			drainLines(ctx, lines, 100*time.Millisecond)
			if err := low(true); err != nil {
				return err
			}
		}
		if c.layout {
			if _, err := evaluate(ctx, cdp, `window.dispatchEvent(new Event('resize')), 'ok'`); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[face] " + what + ": the keys show that they type", keysAgain}}); err != nil {
				return err
			}
			if err := pale(what, false); err != nil {
				return err
			}
		}
		if err := typeT(what); err != nil {
			return err
		}
		if err := pale(what+", after typing", false); err != nil {
			return err
		}
		if err := low(false); err != nil {
			return err
		}
	}
	if err := set("nb-after", "normal"); err != nil {
		return err
	}

	// A password field in the middle of it: the keys type, and the buttons go
	if err := slide(); err != nil {
		return err
	}
	scene := func(s string) error {
		_, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: %q}), 'ok'`, s))
		return err
	}
	if err := scene("password"); err != nil {
		return err
	}
	if _, err := wantClickBar(ctx, cdp, 1, "in a password field", false); err != nil {
		return err
	}
	if err := typeT("in a password field right after a slide"); err != nil {
		return err
	}
	if err := scene("normal"); err != nil {
		return err
	}
	if err := typeT("back from the password field"); err != nil {
		return err
	}

	// The same with a finger that still rests on the keys after its slide, or on the left button: the button is let go, another
	// finger types, and nothing of it is left afterwards
	buttonEcho := regexp.MustCompile(`^SELFTEST echo BUTTON `)
	for _, held := range []bool{false, true} {
		time.Sleep(400 * time.Millisecond)
		what, still := "a finger rests on the keys", [2]float64{tx + 64, ty}
		if held {
			what = "the left button is held"
			if err := slide(); err != nil {
				return err
			}
			if still, err = wantClickBar(ctx, cdp, 1, "after a slide", true); err != nil {
				return err
			}
			drainLines(ctx, lines, 100*time.Millisecond)
			if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: still}); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[face] the left button under the keys is held", leftEcho}}); err != nil {
				return err
			}
		} else if err := rest(); err != nil {
			return err
		}
		drainLines(ctx, lines, 100*time.Millisecond)
		if err := scene("password"); err != nil {
			return err
		}
		if held {
			if err := expect(ctx, lines, []check{{"[face] a password field lets the button go", freeEcho}}); err != nil {
				return err
			}
		}
		if _, err := wantClickBar(ctx, cdp, 1, "in a password field, "+what, false); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: still, 2: {tx, ty}}); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {tx, ty}}); err != nil {
			return err
		}
		// (the lines before the key are looked at, too)
		if err := expectBefore(ctx, lines, "[face] in a password field, "+what+": T of another finger is a key", keyEcho("KeyT", "down", ""), buttonEcho); err != nil {
			return err
		}
		if held {
			// Back at the usual keys, that finger is still there. It must not let go what another one holds by then
			if err := scene("normal"); err != nil {
				return err
			}
			time.Sleep(600 * time.Millisecond)
			if err := inTime("the start of a slide", holdLimit, func() (halfway time.Duration, err error) {
				t0 := time.Now()
				for i := 0; i <= 8; i++ {
					typ := "touchMove"
					if i == 0 {
						typ = "touchStart"
					}
					if err := touches(ctx, cdp, typ, map[int][2]float64{1: still, 2: {tx + 8*float64(i), ty}}); err != nil {
						return 0, err
					}
					if i == 4 {
						halfway = time.Since(t0)
					}
					time.Sleep(20 * time.Millisecond)
				}
				return halfway, touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {tx + 64, ty}})
			}); err != nil {
				return err
			}
			right, err := wantClickBar(ctx, cdp, 2, "after a slide beside a finger that was there before", true)
			if err != nil {
				return err
			}
			drainLines(ctx, lines, 100*time.Millisecond)
			if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: still, 2: right}); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[face] another finger holds the right button", rightEcho}}); err != nil {
				return err
			}
			if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{1: still}); err != nil {
				return err
			}
			if err := expectNone(ctx, lines, "[face] the finger from before lifts: the right button stays down", buttonEcho, 200*time.Millisecond); err != nil {
				return err
			}
			if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[face] the right button is let go", freeEcho}}); err != nil {
				return err
			}
		} else {
			if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
				return err
			}
			if err := expectNone(ctx, lines, "[face] and the first finger lifts without a click", buttonEcho, 200*time.Millisecond); err != nil {
				return err
			}
			if err := scene("normal"); err != nil {
				return err
			}
		}
		if err := typeT("back from the password field, " + what); err != nil {
			return err
		}
	}

	// The same when the key-input field gets the focus
	time.Sleep(600 * time.Millisecond) // the bar takes no tap right after its buttons moved (the scene changed)
	if err := openHudTab(ctx, cdp, "input"); err != nil {
		return err
	}
	if err := slide(); err != nil {
		return err
	}
	if _, err := wantClickBar(ctx, cdp, 1, "with the panel open, after a slide", true); err != nil {
		return err
	}
	if id, err := evaluate(ctx, cdp, `document.getElementById('kf-input').focus({ preventScroll: true }), document.activeElement.id`); err != nil || id != "kf-input" {
		return fmt.Errorf("[face] the key-input field did not get the focus: %q, %v", id, err)
	}
	if _, err := wantClickBar(ctx, cdp, 1, "with the key-input field", false); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('kf-input').blur(), 'ok'`); err != nil {
		return err
	}
	if err := typeT("after the key-input field"); err != nil {
		return err
	}
	if err := setDetails(ctx, cdp, lines, false); err != nil {
		return err
	}

	// A click on the video is the click that the keys waited for
	time.Sleep(400 * time.Millisecond)
	if err := slide(); err != nil {
		return err
	}
	drainLines(ctx, lines, 100*time.Millisecond)
	r, err := evaluate(ctx, cdp, `(() => { const r = document.getElementById('video').getBoundingClientRect(); return JSON.stringify({ x: r.left + r.width / 2, y: r.top + r.height / 2 }); })()`)
	if err != nil {
		return err
	}
	var mid struct{ X, Y float64 }
	if err := json.Unmarshal([]byte(r), &mid); err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, mid.X, mid.Y); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] after a slide, a click on the video", leftEcho}, {"[face] and it is up again", freeEcho}}); err != nil {
		return err
	}
	if err := typeT("after a click on the video"); err != nil {
		return err
	}
	v, err := evaluate(ctx, cdp, `localStorage.removeItem('y2-remote.notebook.after'), document.getElementById('nb-after').value`)
	if err != nil {
		return err
	}
	if v != "normal" {
		return errors.New("[face] the time after a slide is " + v)
	}
	time.Sleep(500 * time.Millisecond)
	return nil
}
