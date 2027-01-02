package main

// The touch bar over the own keyboard (added 2027-01-01; web/touchbar.js), with real touches on the wide Mac keys: what
// it shows when, what each item sends, sliding on the volume, letting go outside, the moment in which it takes no touch,
// and the form without it.

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func runTouchBar(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the touch bar")
	js := func(expr string) (string, error) { return evaluateAwait(ctx, cdp, expr) }
	is := func(name, expr, want string) error {
		got, err := js(expr)
		if err != nil {
			return fmt.Errorf("[bar] %s: %w", name, err)
		}
		if got != want {
			return fmt.Errorf("[bar] %s: %q, want %q", name, got, want)
		}
		fmt.Printf("  ✔ [bar] %s\n", name)
		return nil
	}
	want := func(name, sent string, do func() error) error {
		got, err := sentBy(ctx, lines, 250*time.Millisecond, do)
		if err != nil {
			return fmt.Errorf("[bar] %s: %w", name, err)
		}
		if got != sent {
			return fmt.Errorf("[bar] %s: sent %q, want %q", name, got, sent)
		}
		fmt.Printf("  ✔ [bar] %s\n", name)
		return nil
	}
	box := func(sel string) (l, t, w, h float64, err error) {
		v, err := js(fmt.Sprintf(`(() => { const e = document.querySelector(%q); if (!e || !e.getClientRects().length) return 'null';
		  e.scrollIntoView({ block: 'nearest', inline: 'nearest' }); const r = e.getBoundingClientRect(); return JSON.stringify([r.left, r.top, r.width, r.height]); })()`, sel))
		if err != nil {
			return 0, 0, 0, 0, err
		}
		var r []float64
		if err := json.Unmarshal([]byte(v), &r); err != nil || len(r) != 4 {
			return 0, 0, 0, 0, fmt.Errorf("%s is not shown", sel)
		}
		return r[0], r[1], r[2], r[3], nil
	}
	tap := func(sel string, at float64) error { // at: how far across it
		l, t, w, h, err := box(sel)
		if err != nil {
			return err
		}
		return quickTap(ctx, cdp, l+w*at, t+h/2)
	}
	item := func(id string) string { return "#nb-bar button[data-item=" + id + "]" }
	key := func(id string) error {
		x, y, err := padKeyPoint(ctx, cdp, id)
		if err != nil {
			return err
		}
		return quickTap(ctx, cdp, x, y)
	}
	host := func(low bool) error {
		_, err := js(fmt.Sprintf(`window.__y2SelftestControl({type: 'helper', connected: true, platform: 'linux-wayland', capabilities: [], copy_by_tap: %v}), 'ok'`, low))
		time.Sleep(600 * time.Millisecond)
		return err
	}
	scene := func(s string) error {
		_, err := js(fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: %q}), 'ok'`, s))
		time.Sleep(600 * time.Millisecond)
		return err
	}
	shot := func(name string) error {
		if hudShots == "" {
			return nil
		}
		return saveShot(ctx, cdp, filepath.Join(hudShots, "bar-"+name+".png"))
	}
	press := func(code string) string { return code + ":down " + code + ":up" }
	const shown = `document.getElementById('nb-bar').hidden ? 'hidden' : [...document.querySelectorAll('#nb-bar button')].map((b) => b.dataset.item).join(' ')`
	const normal = "copy paste switch overview play volume"

	// (with the focus in the field for passwords no words are suggested)
	if _, err := js(`document.activeElement.blur(), document.getElementById('nb-on').checked || document.getElementById('nb-on').click(), window.__y2SelftestKeysDefault('auto')`); err != nil {
		return err
	}
	if err := setFold(ctx, cdp, 816, 902, 0); err != nil {
		return err
	}
	if err := host(false); err != nil {
		return err
	}
	// The test before typed a letter, and its words are there unless the keyboard was gone for long enough to be drawn in
	// between: a space ends the word, and the items come a moment later
	if words, err := js(`[...document.querySelectorAll('#nb-sug .sug')].map((b) => b.textContent).join(' ')`); err != nil {
		return err
	} else if strings.TrimSpace(words) != "" {
		fmt.Printf("  (the words of the test before: %s)\n", words)
		if err := key("k-Space"); err != nil {
			return err
		}
	}
	if _, err := waitJS(ctx, cdp, `String(!document.getElementById('nb-bar').hidden && !document.getElementById('nb-bar').classList.contains('dead'))`, "true", 5*time.Second); err != nil {
		return fmt.Errorf("[bar] it does not come: %w", err)
	}
	if err := is("with nothing else to show: the items that were chosen", shown, normal); err != nil {
		return err
	}
	if err := shot("idle"); err != nil {
		return err
	}
	if err := is("its parts are high enough, inside the strip, and a gap is left to the keys", `(() => {
	  const k = document.querySelector('#nb-kbd button').getBoundingClientRect().top, s = document.getElementById('nb-sug').getBoundingClientRect(), bad = [];
	  for (const b of document.querySelectorAll('#nb-esc, #nb-bar button')) {
	    const r = b.getBoundingClientRect();
	    if (r.height < 30 || r.width < 40 || r.top < s.top || k - r.bottom < 5 || b.scrollWidth > b.clientWidth + 1 || !(b.textContent || b.getAttribute('aria-label'))) bad.push(b.id || b.dataset.item);
	  }
	  return bad.join(' ');
	})()`, ""); err != nil {
		return err
	}
	for _, c := range []struct {
		id   string
		at   float64
		sent string
	}{
		{"copy", 0.5, "ControlLeft:down " + press("Insert") + " ControlLeft:up"},
		{"paste", 0.5, "ControlLeft:down " + press("KeyV") + " ControlLeft:up"},
		{"switch", 0.5, "MetaLeft:down " + press("Tab") + " MetaLeft:up"},
		{"overview", 0.5, press("MetaLeft")},
		{"play", 0.5, press("MediaPlayPause")},
		{"volume", 0.15, press("AudioVolumeDown")},
		{"volume", 0.85, press("AudioVolumeUp")},
	} {
		if err := want(fmt.Sprintf("%s at %.2f", c.id, c.at), c.sent, func() error { return tap(item(c.id), c.at) }); err != nil {
			return err
		}
	}
	// A modifier that another finger taps meanwhile is not for the pictures
	if err := want("copy, with Alt tapped while the finger is on it", "ControlLeft:down "+press("Insert")+" ControlLeft:up", func() error {
		l, t, w, h, err := box(item("copy"))
		if err != nil {
			return err
		}
		x, y, err := padKeyPoint(ctx, cdp, "m-alt")
		if err != nil {
			return err
		}
		on, mod := [2]float64{l + w/2, t + h/2}, [2]float64{x, y}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: on}); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: on, 2: mod}); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: mod}); err != nil { // (with points, just those lift)
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if v, err := js(`document.querySelector('#nb-kbd button[data-id=m-alt]').dataset.state || ''`); err != nil || v != "once" {
			return fmt.Errorf("Alt is %q (%v), want it on once", v, err)
		}
		return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
	}); err != nil {
		return err
	}
	if err := want("Esc at the left end", press("Escape"), func() error { return tap("#nb-esc", 0.5) }); err != nil {
		return err
	}
	slide := func(sel string, dx, dy float64) error {
		l, t, w, h, err := box(sel)
		if err != nil {
			return err
		}
		x, y := l+w/2, t+h/2
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil {
			return err
		}
		for i := 1; i <= 6; i++ {
			if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {x + dx*float64(i)/6, y + dy*float64(i)/6}}); err != nil {
				return err
			}
			time.Sleep(16 * time.Millisecond)
		}
		return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
	}
	up := press("AudioVolumeUp")
	if err := want("sliding on the volume: a step of the host's for every 14 px", strings.Join([]string{up, up, up}, ", "), func() error { return slide(item("volume"), 45, 0) }); err != nil {
		return err
	}
	back := func(dx float64) error { // there and back to where it began
		l, t, w, h, err := box(item("volume"))
		if err != nil {
			return err
		}
		x, y := l+w/2, t+h/2
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {x, y}}); err != nil {
			return err
		}
		for _, d := range []float64{dx / 2, dx, dx / 2, 0} {
			if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {x + d, y}}); err != nil {
				return err
			}
			time.Sleep(30 * time.Millisecond)
		}
		return touches(ctx, cdp, "touchEnd", map[int][2]float64{})
	}
	down := press("AudioVolumeDown")
	if err := want("sliding there and back: no step more", strings.Join([]string{up, up, down, down}, ", "), func() error { return back(30) }); err != nil {
		return err
	}
	// A finger that comes down in the moment in which the bar takes none, and stays for long
	if err := want("a finger that came too early and stays presses nothing when it lifts", "", func() error {
		l, t, w, h, err := box(item("paste"))
		if err != nil {
			return err
		}
		if _, err := js(`window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`); err != nil {
			return err
		}
		for _, typ := range []string{"mousePressed", "mouseReleased"} {
			if _, err := cdp.call(ctx, "Input.dispatchMouseEvent", map[string]any{"type": typ, "x": l + w/2, "y": t + h/2, "button": "left", "clickCount": 1}); err != nil {
				return err
			}
			time.Sleep(1200 * time.Millisecond)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := want("letting go far from an item presses nothing", "", func() error { return slide(item("paste"), 0, -60) }); err != nil {
		return err
	}
	if err := want("nor does letting go far from Esc", "", func() error { return slide("#nb-esc", 0, -60) }); err != nil {
		return err
	}

	// Password fields, the lock screen, and a screen of which nothing is known
	for _, s := range []string{"password", "locked", "unknown"} {
		if err := scene(s); err != nil {
			return err
		}
		if err := is(s+": nothing in it but the trackpad", `[...document.querySelectorAll('#nb-bar button')].map((b) => b.dataset.item).join(' ') + '|' + [...document.querySelectorAll('#nb-sug .sug')].map((b) => b.textContent).join('')`, "pad left right|"); err != nil {
			return err
		}
	}
	if err := shot("locked"); err != nil {
		return err
	}
	if err := scene("normal"); err != nil {
		return err
	}
	if err := host(true); err != nil {
		return err
	}
	if err := is("helper-trust low: nothing that switches between programs", shown, "copy paste play volume"); err != nil {
		return err
	}
	if err := host(false); err != nil {
		return err
	}

	// The Fn page: the keys have no row of F keys, the bar has them
	if err := is("the keys have no F keys of their own", `String(document.querySelectorAll('#nb-kbd button[data-id=k-F5], #nb-kbd button[data-id=k-Escape]').length)`, "0"); err != nil {
		return err
	}
	if err := key("p-fn"); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if err := is("on the Fn page: F1 to F12", shown, "F1 F2 F3 F4 F5 F6 F7 F8 F9 F10 F11 F12"); err != nil {
		return err
	}
	if err := shot("fn"); err != nil {
		return err
	}
	if err := want("F5", press("F5"), func() error { return tap(item("F5"), 0.5) }); err != nil {
		return err
	}
	for _, c := range []struct{ sel, sent string }{{item("F4"), press("F4")}, {"#nb-esc", press("Escape")}} {
		if err := want("a modifier tapped once goes with it: "+c.sent, "AltLeft:down "+c.sent+" AltLeft:up", func() error {
			if err := key("m-alt"); err != nil {
				return err
			}
			return tap(c.sel, 0.5)
		}); err != nil {
			return err
		}
	}
	if err := key("p-abc"); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if err := is("and back", shown, normal); err != nil {
		return err
	}

	// The pointer, with nothing below the keys
	if err := runBarPad(ctx, cdp, lines); err != nil {
		return err
	}

	// Words come and go: a tap meant for what was there before does nothing
	if err := want("a word is typed", press("KeyT")+", "+press("KeyH"), func() error {
		if err := key("k-KeyT"); err != nil {
			return err
		}
		time.Sleep(40 * time.Millisecond)
		return key("k-KeyH")
	}); err != nil {
		return err
	}
	if words, err := js(`String([...document.querySelectorAll('#nb-sug .sug')].some((b) => b.textContent))`); err != nil {
		return err
	} else if words != "true" {
		return fmt.Errorf("[bar] no words are suggested for \"th\"")
	}
	if err := is("the words are in its place", shown, "hidden"); err != nil {
		return err
	}
	if err := shot("words"); err != nil {
		return err
	}
	if err := want("the word ends, and a tap where the words were", press("Space"), func() error {
		if err := key("k-Space"); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		l, t, w, h, err := box("#nb-sug")
		if err != nil {
			return err
		}
		return quickTap(ctx, cdp, l+w/2, t+h/2)
	}); err != nil {
		return err
	}
	// The items are back after 1.2 s, and take no touch for 0.4 s more
	if err := want("a tap in the moment in which the items come back", "", func() error {
		v, err := js(`new Promise((res) => { const t0 = performance.now(), f = () => { const b = document.querySelector('#nb-bar button[data-item=paste]');
		  if (!document.getElementById('nb-bar').hidden && b) { const r = b.getBoundingClientRect();
		    for (const t of ['pointerdown', 'pointerup']) b.dispatchEvent(new PointerEvent(t, { bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 78, clientX: r.left + 5, clientY: r.top + 5 }));
		    res('ok'); } else if (performance.now() - t0 > 4000) res('never back'); else requestAnimationFrame(f); }; f(); })`)
		if err == nil && v != "ok" {
			err = fmt.Errorf("the items: %s", v)
		}
		return err
	}); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if err := want("and a moment later", "ControlLeft:down "+press("KeyV")+" ControlLeft:up", func() error { return tap(item("paste"), 0.5) }); err != nil {
		return err
	}

	// Something was selected with the keys: copy, paste and cut come first
	if err := want("Control and A", "ControlLeft:down "+press("KeyA")+" ControlLeft:up", func() error {
		if err := key("m-ctrl"); err != nil {
			return err
		}
		return key("k-KeyA")
	}); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if err := is("after everything was selected: copy, paste and cut first", shown, "copy paste cut switch overview play volume"); err != nil {
		return err
	}
	if err := want("cut", "ControlLeft:down "+press("KeyX")+" ControlLeft:up", func() error { return tap(item("cut"), 0.5) }); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if err := is("then nothing is selected any more", shown, normal); err != nil {
		return err
	}

	// A slide on the keys: the two mouse buttons, and then the items again
	x, y, err := padKeyPoint(ctx, cdp, "k-KeyG")
	if err != nil {
		return err
	}
	time.Sleep(700 * time.Millisecond) // (a slide right after a key is typing)
	if err := padSlide(ctx, cdp, 1, x, y, 80, 20); err != nil {
		return err
	}
	if err := is("after a slide on the keys: the mouse buttons", shown, "left right keys"); err != nil {
		return err
	}
	if err := shot("click"); err != nil {
		return err
	}
	button := func(held string) *regexp.Regexp {
		return regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[` + held + `\]`)
	}
	for _, c := range []struct{ id string }{{"left"}, {"right"}} {
		drainLines(ctx, lines, 300*time.Millisecond)
		if err := tap(item(c.id), 0.5); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{
			{"[bar] " + c.id + " goes down", button(c.id)},
			{"[bar] and up", button("")},
		}); err != nil {
			return err
		}
	}
	time.Sleep(3500 * time.Millisecond)
	if err := is("a while later: the items", shown, normal); err != nil {
		return err
	}

	// The keys move: because a row came into the bar over them (a touch that comes then was meant for something else), or
	// because the person chose it (the next touch counts)
	moved := func(change string) string {
		return `(async () => { const kbd = document.getElementById('nb-kbd'), top = () => kbd.getBoundingClientRect().top;
		  const frames = async (n) => { while (n--) await new Promise(requestAnimationFrame); };
		  const before = top(); let reached = false;
		  const see = (ev) => { if (ev.pointerId === 79) { reached = true; ev.stopImmediatePropagation(); } };
		  kbd.addEventListener('pointerdown', see, true);
		  ` + change + `; await frames(3);
		  const went = top() !== before;
		  for (const t of ['pointerdown', 'pointerup']) kbd.dispatchEvent(new PointerEvent(t, { bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 79 }));
		  kbd.removeEventListener('pointerdown', see, true);
		  return (went ? 'moved' : 'stayed') + ', ' + (reached ? 'taken' : 'dropped'); })()`
	}
	const clip, gain = `document.getElementById('clip-bar')`, `document.getElementById('nb-gain')`
	for _, c := range []struct{ name, change, want string }{
		// (with the room under the keys, which then move with the bar; otherwise the video takes up the difference)
		{"the person gives the room to the trackpad: the next touch counts", gain + `.value = 'pad', ` + gain + `.dispatchEvent(new Event('change'))`, "moved, taken"},
		{"a row comes into the bar above: a touch on the keys is dropped", clip + `.hidden = !` + clip + `.hidden`, "moved, dropped"},
		{"and goes", clip + `.hidden = !` + clip + `.hidden`, "moved, dropped"},
		{"and back to the keys", gain + `.value = 'keys', ` + gain + `.dispatchEvent(new Event('change'))`, "moved, taken"},
		{"a row comes into the bar, which grows over the video: a touch is dropped as well", clip + `.hidden = !` + clip + `.hidden`, "stayed, dropped"},
		{"and goes again", clip + `.hidden = !` + clip + `.hidden`, "stayed, dropped"},
	} {
		if err := is(c.name, moved(c.change), c.want); err != nil {
			return err
		}
		time.Sleep(1200 * time.Millisecond)
	}
	if _, err := js(gain + `.value = 'none', ` + gain + `.dispatchEvent(new Event('change')), localStorage.removeItem('y2-remote.notebook.gain'), 'ok'`); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)

	// Its settings
	if err := is("an item is taken out and another added", `(() => { document.querySelector('#tb-list button:last-child').click();
	  const a = document.getElementById('tb-add'); a.value = 'undo'; a.dispatchEvent(new Event('change')); return `+shown+`; })()`,
		"paste switch overview play volume undo"); err != nil {
		return err
	}
	if err := is("without it: the keys have Esc and the F keys again, and there is no bar", `new Promise((res) => { document.getElementById('tb-on').click();
	  setTimeout(() => res([document.querySelectorAll('#nb-kbd button[data-id=k-F5], #nb-kbd button[data-id=k-Escape]').length, document.getElementById('nb-esc').hidden, `+shown+`].join(' ')), 300); })`,
		"2 true hidden"); err != nil {
		return err
	}
	if err := is("both are kept on the device", `localStorage.getItem('y2-remote.notebook.bar')`, `{"on":false,"items":["paste","switch","overview","play","volume","undo"]}`); err != nil {
		return err
	}

	// A click that does not say what made it belongs to the finger that was lifted last: that of a dropped touch is dropped,
	// also with a count of 0 (at the same place; elsewhere, that is a screen reader)
	if err := is("a click without the kind of its pointer", `(async () => {
	  const bar = document.getElementById('hud-bar'), clip = document.getElementById('clip-bar');
	  const el = bar.appendChild(document.createElement('i')), other = bar.appendChild(document.createElement('i'));
	  const wait = (ms) => new Promise((res) => setTimeout(res, ms));
	  let clicks = 0; for (const e of [el, other]) e.addEventListener('click', () => { clicks++; });
	  const send = (t, id) => el.dispatchEvent(new PointerEvent(t, { pointerType: 'touch', pointerId: id, bubbles: true, cancelable: true }));
	  const click = (detail, on = el) => { clicks = 0; on.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, detail })); return clicks; };
	  const out = [];
	  clip.hidden = true; await wait(1200); clip.hidden = true; await null; // hidden again: nothing moved
	  send('pointerdown', 91); send('pointerup', 91); out.push(click(1));
	  send('pointerdown', 92); send('pointerup', 92);
	  clip.hidden = false; await null;
	  send('pointerdown', 93); out.push(click(1)); // that of 92
	  send('pointerup', 93); out.push(click(1), click(0), click(0, other));
	  clip.hidden = true; el.remove(); other.remove(); await wait(1200);
	  return out.join(' '); })()`, "1 1 0 0 1"); err != nil {
		return err
	}
	if err := is("in the clipboard row, Download comes where Copy was: a tap is dropped", `(async () => {
	  const $ = (id) => document.getElementById(id), bar = $('hud-bar'), clip = $('clip-bar'), copy = $('clip-copy'), load = $('clip-download');
	  const was = [clip, copy, load].map((e) => [e, e.hidden]), wait = (ms) => new Promise((res) => setTimeout(res, ms));
	  const el = bar.appendChild(document.createElement('i')), out = [];
	  let id = 95, reached = 0; el.addEventListener('pointerdown', () => { reached++; });
	  const send = () => { reached = 0; id++; for (const t of ['pointerdown', 'pointerup']) el.dispatchEvent(new PointerEvent(t, { pointerType: 'touch', pointerId: id, bubbles: true, cancelable: true })); out.push(reached); };
	  clip.hidden = copy.hidden = false; load.hidden = true; await wait(1200);
	  copy.hidden = true; copy.hidden = false; await null; send(); // drawn anew, with the same button
	  copy.hidden = true; load.hidden = false; await null; send();
	  for (const [e, h] of was) e.hidden = h;
	  el.remove(); await wait(1200);
	  return out.join(' '); })()`, "1 0"); err != nil {
		return err
	}

	// The bar above: whatever the status line says, each mark is seen and can be pressed, and nothing moves. In the
	// language with the longest buttons as well, and with the edges of a phone that lies on its side
	for _, c := range []struct {
		w, edge int
		lang    string
	}{{375, 0, "en"}, {600, 0, "en"}, {719, 0, "en"}, {720, 0, "en"}, {744, 0, "en"}, {820, 0, "en"}, {1024, 0, "en"},
		{375, 0, "ja"}, {719, 0, "ja"}, {720, 0, "ja"}, {744, 0, "ja"}, {820, 0, "ja"}, {744, 47, "en"}} {
		w := c.w
		if err := setFold(ctx, cdp, w, 1000, 0); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": 0, "right": c.edge, "bottom": 0, "left": c.edge}}); err != nil {
			return fmt.Errorf("Emulation.setSafeAreaInsetsOverride: %w", err)
		}
		if _, err := js(`Y2I18n.setLang('` + c.lang + `'), 'ok'`); err != nil {
			return err
		}
		time.Sleep(700 * time.Millisecond)
		v, err := evaluateAwait(ctx, cdp, `(async () => {
		  const $ = (id) => document.getElementById(id), frames = async (n) => { while (n--) await new Promise(requestAnimationFrame); };
		  const bar = $('hud-bar'), bad = [], lines = [];
		  const marks = { 'st-alert': 'The keyboard layout of the host is not the one that is set here: ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'st-blocked': '',
		    'st-scene': 'Password field: send with "Key input", as the host does not take a text there', 'st-sound': '' };
		  const all = [...Object.keys(marks), 'st-sum', 'tm-warning', 'term-open', 'clip-open', 'zoom-reset'];
		  const was = all.map((id) => [$(id), $(id).hidden, $(id).textContent]);
		  const where = () => ['nb', 'stage', 'hud-more', 'st-line'].map((id) => { const r = $(id).getBoundingClientRect(); return [id === 'hud-more' ? r.left : 0, r.top, id === 'st-line' ? 0 : r.height].map(Math.round); }).join(' / ');
		  for (const warning of [false, true]) {
		    let first = '';
		    for (const on of [[], ['st-sound'], ['st-scene', 'st-sound'], ['st-blocked', 'st-scene', 'st-sound'], Object.keys(marks)]) for (const [sum, zoom] of [['9 fps', false], ['120 fps \u00b7 Windows', true]]) {
		      for (const [e] of was) e.hidden = e.id !== 'st-sum';
		      for (const id of [...on, 'term-open', 'clip-open', ...(warning ? ['tm-warning'] : []), ...(zoom ? ['zoom-reset'] : [])]) { $(id).hidden = false; if (marks[id]) $(id).textContent = marks[id]; }
		      $('zoom-reset').textContent = 'Fit (150%)';
		      await frames(4); // the page itself notices
		      $('st-sum').textContent = sum;
		      const say = on.length + ' marks, ' + sum + (warning ? ', a warning' : '');
		      // (without room for the buttons they can be scrolled sideways, under "...")
		      for (const id of [...on, 'st-conn', 'hud-more', ...(innerWidth < 600 || Y2I18n.lang() === 'ja' ? [] : ['term-open']),...(warning ? ['tm-warning'] : [])]) {
		        const r = $(id).getBoundingClientRect();
		        if (r.width < (id === 'st-conn' ? 1 : 28)) bad.push(id + ' is ' + Math.round(r.width) + ' wide with ' + say);
		        for (const x of [r.left + 3, id === 'st-conn' ? r.left + 20 : r.right - 3]) {
		          const hit = document.elementFromPoint(x, r.top + r.height / 2);
		          if (!hit || !$(id).contains(hit)) bad.push(id + ' is not seen with ' + say + ' at ' + Math.round(x));
		        }
		      }
		      const at = innerWidth < 720 ? where().replace(/\/ [-\d]+,(?=[-\d]+,[-\d]+ \/ 0)/, '/ ') : where(); // (in its own line "..." goes right for the zoom)
		      if (!first) { first = at; lines.push(bar.offsetHeight); } else if (at !== first) bad.push('it moved with ' + say + ': ' + first + ' to ' + at);
		    }
		  }
		  for (const [e, hidden, text] of was) { e.hidden = hidden; if (e.id in marks || e.id === 'zoom-reset') e.textContent = text; }
		  await frames(4);
		  if ($('hud').dataset.layout !== 'notebook') bad.push('not the split screen');
		  if ((lines[0] < 50) !== (innerWidth >= 720)) bad.push('the bar is ' + lines[0] + ' high');
		  return bad.slice(0, 6).join(', ') || 'ok ' + lines.join(' '); })()`)
		if err != nil {
			return err
		}
		if s := fmt.Sprint(v); !strings.HasPrefix(s, "ok") {
			return fmt.Errorf("[bar] the status line in a window of %d px (%s, edges of %d): %s", w, c.lang, c.edge, s)
		}
		fmt.Printf("  ✔ [bar] in a window of %d px (%s, edges of %d) every mark of the status line is seen, and none moves anything (the bar's height, without and with a warning: %v)\n", w, c.lang, c.edge, v)
	}
	if _, err := cdp.call(ctx, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{}}); err != nil {
		return fmt.Errorf("Emulation.setSafeAreaInsetsOverride: %w", err)
	}

	// A narrow window: the items only, inside the window
	if _, err := js(`document.getElementById('tb-on').click(), 'ok'`); err != nil {
		return err
	}
	if err := setFold(ctx, cdp, 390, 844, 0); err != nil {
		return err
	}
	time.Sleep(900 * time.Millisecond)
	if err := shot("narrow"); err != nil {
		return err
	}
	if err := want("in a narrow window the last item can be reached and pressed", "ControlLeft:down "+press("KeyZ")+" ControlLeft:up", func() error { return tap(item("undo"), 0.5) }); err != nil {
		return err
	}
	if err := want("once, also when its click has a count of 0", "ControlLeft:down "+press("KeyZ")+" ControlLeft:up", func() error {
		_, err := js(`(() => { const b = document.querySelector('` + item("undo") + `'), r = b.getBoundingClientRect();
		  const at = { pointerType: 'touch', pointerId: 97, bubbles: true, cancelable: true, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 };
		  for (const t of ['pointerdown', 'pointerup']) b.dispatchEvent(new PointerEvent(t, at));
		  b.dispatchEvent(new MouseEvent('click', { ...at, detail: 0 })); return 'ok'; })()`)
		return err
	}); err != nil {
		return err
	}
	if _, err := js(`localStorage.removeItem('y2-remote.notebook.bar'), window.__y2SelftestKeysDefault('full'), document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	return setFold(ctx, cdp, 390, 844, 0)
}
