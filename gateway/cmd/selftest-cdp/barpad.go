package main

// The own keyboard without a trackpad below the keys (web/app.js padGone): the pointer can be moved and clicked with in
// every state, also where a slide on the keys does nothing, and the keys stay where they are meanwhile.

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

var (
	anyButtonEcho = regexp.MustCompile(`^SELFTEST echo BUTTON `)
	wheelAt       = regexp.MustCompile(`^SELFTEST echo WHEEL #\d+ (x=\S+ y=\S+)`)
)

const (
	barItemsJS = `document.getElementById('nb-bar').hidden ? 'hidden' : [...document.querySelectorAll('#nb-bar button')].map((b) => b.dataset.item).join(' ')`
	barWhereJS = `(() => { const r = (s) => { const b = document.querySelector(s).getBoundingClientRect(); return [b.top, b.bottom].map(Math.round).join('-'); };
	  return r('#stage') + ' ' + r('#nb-sug') + ' ' + r('#nb-kbd'); })()`
)

// runBarPad expects the own keyboard with the Mac's keys, in a wide window, with nothing below it and the touch bar idle.
func runBarPad(ctx context.Context, cdp *client, lines <-chan string) error {
	js := func(expr string) (string, error) { return evaluateAwait(ctx, cdp, expr) }
	wait := func(name, expr, want string) error {
		got, err := waitJS(ctx, cdp, expr, want, 4*time.Second)
		if err != nil {
			return fmt.Errorf("[bar pad] %s: %q, want %q (%w)", name, got, want, err)
		}
		fmt.Printf("  ✔ [bar pad] %s\n", name)
		return nil
	}
	// shows waits for these items, and until they take a finger
	shows := func(name, items string) error {
		return wait(name, `(`+barItemsJS+`) + (document.getElementById('nb-bar').classList.contains('dead') ? ' dead' : '')`, items)
	}
	middle := func(sel string) (x, y float64, err error) {
		v, err := js(fmt.Sprintf(`(() => { const r = document.querySelector(%q).getBoundingClientRect(); return (r.left + r.width / 2) + ' ' + (r.top + r.height / 2); })()`, sel))
		if err != nil {
			return 0, 0, err
		}
		_, err = fmt.Sscan(v, &x, &y)
		return x, y, err
	}
	item := func(id string) string { return "#nb-bar button[data-item=" + id + "]" }
	tap := func(sel string) error {
		x, y, err := middle(sel)
		if err != nil {
			return err
		}
		return quickTap(ctx, cdp, x, y)
	}
	scene := func(s string) error {
		_, err := js(fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: %q}), 'ok'`, s))
		return err
	}
	// pointer: the trackpad in the bar moves and drags (a tap there is a finger that slipped off the keys), and both buttons
	// click
	pointer := func(where string) error {
		drainLines(ctx, lines, 250*time.Millisecond)
		x, y, err := middle(item("pad"))
		if err != nil {
			return err
		}
		// (from the bar down over the keys: it goes on there)
		if err := padSlide(ctx, cdp, 1, x, y, 40, 90); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[bar pad] " + where + ": a slide from the bar moves the pointer", motionEcho}}); err != nil {
			return err
		}
		if err := noKeys(lines, where+", a slide from the bar over the keys", 400*time.Millisecond); err != nil {
			return err
		}
		if err := quickTap(ctx, cdp, x, y); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil { // and one that rests there
			return err
		}
		time.Sleep(700 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
			return err
		}
		if err := expectNone(ctx, lines, "[bar pad] "+where+": a tap there does not click", anyButtonEcho, 400*time.Millisecond); err != nil {
			return err
		}
		drainLines(ctx, lines, 100*time.Millisecond)
		// Twice, as a pointer that moved before the first scroll is only seen in where the next one is
		at := map[string]bool{}
		for range 2 {
			if err := padSlide(ctx, cdp, 2, x-15, y, 0, 60); err != nil {
				return err
			}
			n := 0
			for end := time.After(400 * time.Millisecond); end != nil; {
				select {
				case l := <-lines:
					if motionEcho.MatchString(l) || anyButtonEcho.MatchString(l) {
						return fmt.Errorf("[bar pad] %s: two fingers on the bar: %s", where, l)
					}
					if p := wheelAt.FindStringSubmatch(l); p != nil {
						at[p[1]] = true
						n++
					}
				case <-end:
					end = nil
				}
			}
			if n == 0 {
				return fmt.Errorf("[bar pad] %s: two fingers on the bar did not scroll", where)
			}
		}
		if len(at) != 1 {
			return fmt.Errorf("[bar pad] %s: two fingers on the bar moved the pointer: %v", where, at)
		}
		fmt.Printf("  ✔ [bar pad] %s: two fingers scroll, and the pointer stays where it is\n", where)
		if err := tap(item("right")); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[bar pad] " + where + ": the right button", rightEcho}, {"[bar pad] and it is up again", freeEcho}}); err != nil {
			return err
		}
		lx, ly, err := middle(item("left"))
		if err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {lx, ly}}); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {lx, ly}, 2: {x, y}}); err != nil {
			return err
		}
		for i := 1; i <= 5; i++ {
			if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {lx, ly}, 2: {x - 8*float64(i), y}}); err != nil {
				return err
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := expect(ctx, lines, []check{{"[bar pad] " + where + ": the left button is held", leftEcho}, {"[bar pad] and another finger moves the pointer with it", motionEcho}}); err != nil {
			return err
		}
		if err := expectNone(ctx, lines, "[bar pad] the button stays down", freeEcho, 200*time.Millisecond); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[bar pad] let go", freeEcho}}); err != nil {
			return err
		}
		if err := tap(item("left")); err != nil { // (after the drag something could be selected; after a click not)
			return err
		}
		return expect(ctx, lines, []check{{"[bar pad] " + where + ": the left button", leftEcho}, {"[bar pad] and it is up again", freeEcho}})
	}

	before, err := js(barItemsJS)
	if err != nil {
		return err
	}
	where, err := js(barWhereJS)
	if err != nil {
		return err
	}
	stays := func(name string) error { return wait(name+": the keys are where they were", barWhereJS, where) }
	if err := wait("nothing is below the keys but a small gap", `(() => { const k = document.getElementById('nb-kbd').getBoundingClientRect().bottom;
	  return String(document.getElementById('nb-pad').getClientRects().length === 0 && innerHeight - k >= 4 && innerHeight - k < 40); })()`, "true"); err != nil {
		return err
	}
	drainLines(ctx, lines, 250*time.Millisecond)
	v, err := js(`String((document.getElementById('nb-kbd').getBoundingClientRect().bottom + innerHeight) / 2)`)
	if err != nil {
		return err
	}
	var gap float64
	if _, err := fmt.Sscan(v, &gap); err != nil {
		return err
	}
	if err := quickTap(ctx, cdp, 300, gap); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[bar pad] a tap in the gap does not click", leftEcho, 300*time.Millisecond); err != nil {
		return err
	}

	for _, on := range []bool{true, false} {
		name, rest := "with the bar", before
		if !on {
			name, rest = "with the bar switched off", "hidden"
			if _, err := js(`document.getElementById('tb-on').click(), 'ok'`); err != nil {
				return err
			}
			time.Sleep(600 * time.Millisecond)
			if where, err = js(barWhereJS); err != nil {
				return err
			}
		}
		for _, s := range []string{"password", "locked"} {
			if err := scene(s); err != nil {
				return err
			}
			if err := shows(name+", "+s+": a trackpad is over the keys", "pad left right"); err != nil {
				return err
			}
			if err := stays(s); err != nil {
				return err
			}
			if err := pointer(s); err != nil {
				return err
			}
			// Space held is a key there, no trackpad: a space could be missing in the password
			if sx, sy, err := padKeyPoint(ctx, cdp, "k-Space"); err != nil {
				return err
			} else if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {sx, sy}}); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[bar pad] " + s + ": Space held types spaces", keyEcho("Space", "down", "")}}); err != nil {
				return err
			}
			if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
				return err
			}
			// The finger of the next key slips up into the bar: nothing is clicked, also not with the buttons
			for _, id := range []string{"left", "pad", "right"} {
				if err := tap(item(id)); err != nil {
					return err
				}
			}
			if err := expectNone(ctx, lines, "[bar pad] "+s+": right after a key, the bar does not click", anyButtonEcho, 200*time.Millisecond); err != nil {
				return err
			}
			x, y, err := middle(item("pad"))
			if err != nil {
				return err
			}
			// Also not when the finger that slipped moved a little there
			if err := tapPadKey(ctx, cdp, "k-KeyT"); err != nil {
				return err
			}
			if err := padSlide(ctx, cdp, 1, x, y, 20, 0); err != nil {
				return err
			}
			if err := tap(item("left")); err != nil {
				return err
			}
			if err := expectNone(ctx, lines, "[bar pad] "+s+": nor after a finger that slipped and moved a little", anyButtonEcho, 200*time.Millisecond); err != nil {
				return err
			}
			if err := padSlide(ctx, cdp, 1, x, y, -60, 0); err != nil {
				return err
			}
			if err := tap(item("left")); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{{"[bar pad] " + s + ": but at once after the pointer was moved", leftEcho}, {"[bar pad] and it is up again", freeEcho}}); err != nil {
				return err
			}
			drainLines(ctx, lines, 250*time.Millisecond)
		}
		if on && hudShots != "" {
			if err := saveShot(ctx, cdp, hudShots+"/bar-pad.png"); err != nil {
				return err
			}
		}
		if err := scene("normal"); err != nil {
			return err
		}
		if err := shows(name+": and it goes with them", rest); err != nil {
			return err
		}
		// A finger that came down before the trackpad could be seen was for what was there before, however late the page,
		// busy just then, gets to it
		late := func(busy int) error {
			got, err := js(fmt.Sprintf(`(() => { if (%[1]d) window.__y2SelftestControl({type: 'input_scene', scene: 'password'});
			  const tap = ['pointerdown', 'pointerup'].map((t) => new PointerEvent(t, { pointerId: 77, pointerType: 'touch', isPrimary: true, bubbles: true, cancelable: true, buttons: t === 'pointerdown' ? 1 : 0 }));
			  const end = performance.now() + %[1]d; while (performance.now() < end);
			  const b = document.querySelector('#nb-bar button[data-item=left]');
			  if (!b) return 'no button';
			  for (const ev of tap) b.dispatchEvent(ev);
			  return 'ok'; })()`, busy))
			if err == nil && got != "ok" {
				err = fmt.Errorf("[bar pad] late tap: %s", got)
			}
			return err
		}
		drainLines(ctx, lines, 250*time.Millisecond)
		if err := late(700); err != nil {
			return err
		}
		if err := expectNone(ctx, lines, "[bar pad] "+name+": a tap from before the trackpad was drawn does not click", anyButtonEcho, 300*time.Millisecond); err != nil {
			return err
		}
		if err := shows(name+": then it takes one", "pad left right"); err != nil {
			return err
		}
		if err := late(0); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[bar pad] the same tap clicks now", leftEcho}, {"[bar pad] and it is up again", freeEcho}}); err != nil {
			return err
		}
		if err := scene("normal"); err != nil {
			return err
		}
		if err := shows(name+": back again", rest); err != nil {
			return err
		}

		// A slide on the keys: the buttons, the line of the time left, and the way back to typing
		time.Sleep(700 * time.Millisecond)
		x, y, err := padKeyPoint(ctx, cdp, "k-KeyG")
		if err != nil {
			return err
		}
		if err := padSlide(ctx, cdp, 1, x, y, 80, 20); err != nil {
			return err
		}
		if err := shows(name+", after a slide on the keys: the mouse buttons", "left right keys"); err != nil {
			return err
		}
		if err := stays("after a slide"); err != nil {
			return err
		}
		if err := wait("the line of the time left is seen over them", `(() => { const l = document.getElementById('nb-left'), r = l.getBoundingClientRect(), s = document.getElementById('nb-sug').getBoundingClientRect();
		  return String(!l.hidden && r.height > 0 && r.top >= s.top && r.bottom <= s.bottom && r.width > 0); })()`, "true"); err != nil {
			return err
		}
		if err := tap(item("keys")); err != nil {
			return err
		}
		if err := shows(name+": back to typing", rest); err != nil {
			return err
		}
		if err := wait("the line is gone, and the keys are not pale", `String(document.getElementById('nb-left').hidden && !document.getElementById('nb-kbd').classList.contains('as-pad'))`, "true"); err != nil {
			return err
		}
	}
	if _, err := js(`document.getElementById('tb-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := shows("the bar is back", before); err != nil {
		return err
	}
	if where, err = js(barWhereJS); err != nil { // (the strip is higher with the bar)
		return err
	}

	// The key input field
	if v, err := js(`(() => { const b = document.getElementById('kf-input'); window.kfWas = [];
	  for (let e; (e = b.closest('[hidden]'));) { e.hidden = false; window.kfWas.push(e); }
	  b.focus({ preventScroll: true }); return String(document.activeElement === b); })()`); err != nil || v != "true" {
		return fmt.Errorf("[bar pad] the key input field takes the focus: %q (%w)", v, err)
	}
	if err := shows("in the key input field: a trackpad is over the keys", "pad left right"); err != nil {
		return err
	}
	if err := pointer("the key input field"); err != nil {
		return err
	}
	if _, err := js(`document.activeElement.blur(), window.kfWas.forEach((e) => { e.hidden = true; }), 'ok'`); err != nil {
		return err
	}
	if err := shows("and not without it", before); err != nil {
		return err
	}
	if err := stays("after the key input field"); err != nil {
		return err
	}

	// The Fn page, with "Until ⌨ is pressed": the buttons come there as well, or there would be no way back to typing
	after := func(v string) error {
		_, err := js(fmt.Sprintf(`(() => { const e = document.getElementById('nb-after'); e.value = %q; e.dispatchEvent(new Event('change')); return 'ok'; })()`, v))
		return err
	}
	if err := after("stay"); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "p-fn"); err != nil {
		return err
	}
	const fkeys = "F1 F2 F3 F4 F5 F6 F7 F8 F9 F10 F11 F12"
	if err := shows("on the Fn page", fkeys); err != nil {
		return err
	}
	time.Sleep(700 * time.Millisecond) // (a slide right after a key is typing)
	fx, fy, err := middle(`#nb-kbd button[data-id^="k-"]`)
	if err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 1, fx, fy, 80, 20); err != nil {
		return err
	}
	if err := shows("on the Fn page, after a slide on the keys: the mouse buttons", "left right keys"); err != nil {
		return err
	}
	if err := tap(item("keys")); err != nil {
		return err
	}
	if err := shows("and the F keys after ⌨", fkeys); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "p-abc"); err != nil {
		return err
	}
	if err := shows("the letters are back", before); err != nil {
		return err
	}
	if err := after("normal"); err != nil {
		return err
	}
	if _, err := js(`localStorage.removeItem('y2-remote.notebook.after'), 'ok'`); err != nil {
		return err
	}
	drainLines(ctx, lines, 250*time.Millisecond)

	// With a modifier locked: Space held moves the pointer, a tap beside it and the buttons click with the modifier
	sx, sy, err := padKeyPoint(ctx, cdp, "k-Space")
	if err != nil {
		return err
	}
	tx, ty, err := padKeyPoint(ctx, cdp, "k-KeyT")
	if err != nil {
		return err
	}
	cx, cy, err := padKeyPoint(ctx, cdp, "m-ctrl")
	if err != nil {
		return err
	}
	// (the page is busy between the two taps, as on a slow phone: what counts is when the finger touched)
	if _, err := js(`window.addEventListener('pointerup', () => setTimeout(() => { const end = performance.now() + 450; while (performance.now() < end); }, 0), { capture: true, once: true }), 'ok'`); err != nil {
		return err
	}
	if err := doubleTap(ctx, cdp, [2]float64{cx, cy}, [2]float64{cx, cy}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[bar pad] two taps on Control hold it, also when the page is busy between them", keyEcho("ControlLeft", "down", "ctrl")}}); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {sx, sy}}); err != nil {
		return err
	}
	if err := shows("with Control, Space held: the mouse buttons", "left right keys"); err != nil {
		return err
	}
	for i := 1; i <= 6; i++ {
		if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {sx + 8*float64(i), sy - 4*float64(i)}}); err != nil {
			return err
		}
		time.Sleep(16 * time.Millisecond)
	}
	hold := [2]float64{sx + 48, sy - 24}
	if err := expect(ctx, lines, []check{{"[bar pad] the finger on Space moves the pointer", motionEcho}}); err != nil {
		return err
	}
	rx, ry, err := middle(item("right"))
	if err != nil {
		return err
	}
	for _, c := range []struct {
		name string
		x, y float64
		echo check
	}{
		{"a tap on T", tx, ty, check{"[bar pad] a tap beside it clicks", leftEcho}},
		{"the right button", rx, ry, check{"[bar pad] the right button there", rightEcho}},
	} {
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: hold, 2: {c.x, c.y}}); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {c.x, c.y}}); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{c.echo, {"[bar pad] and it is up again", freeEcho}}); err != nil {
			return err
		}
		time.Sleep(400 * time.Millisecond)
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	if err := noKeys(lines, "Space held with Control", 400*time.Millisecond); err != nil {
		return err
	}
	if err := quickTap(ctx, cdp, cx, cy); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[bar pad] Control is let go", keyEcho("ControlLeft", "up", "")}}); err != nil {
		return err
	}
	if err := shows("the items again", before); err != nil {
		return err
	}
	return stays("at the end")
}
