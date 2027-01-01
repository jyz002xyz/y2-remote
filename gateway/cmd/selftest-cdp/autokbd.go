package main

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

var checkAutoKbd bool // -auto-keyboard

// lateTaps makes the page tap by itself whenever the own keyboard has come or gone, because a tap from here can come
// seconds later on a busy machine, and then the page is right to take it. The page is also kept busy for longer than
// SETTLE_MS, twice, as when it reads the dictionary. So a guard that counts from the change and not from when it could be
// seen, or to when the page got to the tap and not to when the finger came down, lets a tap through on any machine.
//   - "before it is drawn": right after the code that made the change. Then the page is busy
//   - "as soon as it is drawn": in the frame in which the guard starts to count
//   - "before the page had time for it" (a pen), "on the bar": made in that frame, but handled after the page was busy
//
// A tap is a pointerdown, a pointerup and a click. end() stops this, and then tries one change of the clipboard row
const lateTaps = `(() => {
  const log = console.log, ms = window.Y2AutoKbd.SETTLE_MS + 100;
  const video = document.getElementById('video'), clip = document.getElementById('clip-bar');
  const [bar, beside] = [document.getElementById('hud-bar'), document.body].map((parent) => {
    const el = document.createElement('i'); el.hidden = true; parent.append(el); return el; });
  let dropped = false, reached = [], id = 77;
  for (const el of [video, bar, beside]) for (const t of ['pointerdown', 'pointerup', 'click']) el.addEventListener(t, (ev) => {
    if (ev.pointerId >= 77) reached.push(t); });
  const make = (pointerType = 'touch') => { const r = video.getBoundingClientRect(); id++;
    return ['pointerdown', 'pointerup', 'click'].map((t) => new PointerEvent(t, { pointerType, pointerId: id, isPrimary: true,
      bubbles: true, cancelable: true, buttons: t === 'pointerdown' ? 1 : 0, clientX: r.left + r.width * 0.8, clientY: r.top + r.height * 0.5 })); };
  const send = (el, tap) => { dropped = false; reached = [];
    for (const ev of tap) el.dispatchEvent(ev);
    return dropped && !reached.length ? 'dropped' : 'taken'; };
  const late = (name, el, tap) => { const r = send(el, tap); log('SELFTEST late tap ' + name + ': ' + r); };
  const busy = () => { const t = performance.now(); while (performance.now() - t < ms); };
  const spy = (on) => { console.log = (...a) => { log(...a);
    if (String(a[0]).startsWith('SELFTEST tap dropped')) dropped = true;
    if (!on || !/^SELFTEST notebook switch=(true|false) auto$/.test(a[0])) return;
    queueMicrotask(() => {
      late('before it is drawn', video, make());
      busy();
      requestAnimationFrame(() => requestAnimationFrame(() => {
        late('as soon as it is drawn', video, make());
        const pen = make('pen'), button = make();
        busy();
        late('before the page had time for it', video, pen);
        late('on the bar', bar, button);
      }));
    }); }; };
  spy(true);
  window.y2LateTaps = { end: async () => {
    spy(false);
    await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(done, ms))));
    clip.hidden = !clip.hidden;
    await null; // the observer of the page comes first
    const r = 'bar: ' + send(bar, make()) + ', beside it: ' + send(beside, make());
    clip.hidden = !clip.hidden;
    console.log = log; bar.remove(); beside.remove();
    return r; } };
  return 'ok'; })()`

// runAutoKbd checks the own keyboard that comes and goes by itself, on a phone, with a mock helper where a click in the
// left half of the screen goes to a text field and one in the right half leaves it (-text-fields).
func runAutoKbd(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the own keyboard by itself")
	for _, s := range []struct {
		method string
		params any
	}{
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 1, "mobile": true}},
		{"Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}},
	} {
		if _, err := cdp.call(ctx, s.method, s.params); err != nil {
			return fmt.Errorf("%s: %w", s.method, err)
		}
	}
	time.Sleep(500 * time.Millisecond)
	tap := func(x float64) error {
		px, py, err := videoPoint(ctx, cdp, x, 0.5)
		if err != nil {
			return err
		}
		return tapAt(ctx, cdp, px, py)
	}
	// settled waits until the page takes taps again after it moved by itself (createGuard in web/autokbd.js counts its
	// SETTLE_MS from two drawn frames; on a busy machine those come late, so a fixed time from here is not enough)
	settled := func() error {
		_, err := evaluateAwait(ctx, cdp, `new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(() => done('ok'), window.Y2AutoKbd.SETTLE_MS + 100))))`)
		return err
	}
	see := func(name, line string) error {
		return expect(ctx, lines, []check{{"[auto keyboard] " + name, regexp.MustCompile(`^SELFTEST ` + line + `$`)}})
	}
	// quiet: neither the host's answer nor the keyboard for a while
	quiet := func(name, bad string, d time.Duration) error {
		re := regexp.MustCompile(`^SELFTEST ` + bad)
		for wait := time.After(d); ; {
			select {
			case l := <-lines:
				if re.MatchString(l) {
					return fmt.Errorf("[auto keyboard] %s: %s", name, l)
				}
			case <-wait:
				fmt.Println("  ✔ [auto keyboard] " + name)
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	key := func(typ string) error {
		_, err := cdp.call(ctx, "Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "a", "code": "KeyA", "windowsVirtualKeyCode": 65})
		return err
	}
	const (
		field  = `text_field true`
		away   = `text_field false`
		opened = `notebook switch=true auto`
		closed = `notebook switch=false auto`
	)
	v, err := evaluate(ctx, cdp, `document.activeElement.blur(), String(document.getElementById('nb-auto-row').hidden || document.getElementById('nb-auto').checked)`)
	if err != nil || v != "false" {
		return fmt.Errorf("[auto keyboard] the switch should be there and off (%q, %v)", v, err)
	}
	if err := tap(0.2); err != nil {
		return err
	}
	if err := quiet("off: the host says nothing, and nothing opens", `(text_field|notebook switch)`, time.Second); err != nil {
		return err
	}
	if err := tap(0.8); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('nb-auto').click(), 'ok'`); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)

	if _, err := evaluate(ctx, cdp, lateTaps); err != nil {
		return err
	}
	// late: all the taps of lateTaps after one change were dropped, and nothing was sent to the host from the change on
	late := func(change, line string) error {
		cs := []check{{"[auto keyboard] " + change, regexp.MustCompile(`^SELFTEST ` + line + `$`)}}
		for _, name := range []string{"before it is drawn", "as soon as it is drawn", "before the page had time for it", "on the bar"} {
			cs = append(cs, check{"[auto keyboard] " + change + ": dropped a tap " + name, regexp.MustCompile(`^SELFTEST late tap ` + name + `: dropped$`)})
		}
		const bad = `^SELFTEST (late tap .*: taken|sent input button|text_field)`
		if err := expectWithout(ctx, lines, cs, regexp.MustCompile(bad), "[auto keyboard] "+change+": a tap that was aimed at something else"); err != nil {
			return err
		}
		return quiet("neither of them was sent to the host", `(sent input button|text_field)`, 500*time.Millisecond)
	}
	if err := tap(0.2); err != nil {
		return err
	}
	if err := see("a tap into a text field", field); err != nil {
		return err
	}
	if err := late("the keyboard opened", opened); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `String(localStorage.getItem('y2-remote.notebook'))`); err != nil || v == "1" {
		return fmt.Errorf("[auto keyboard] opened by itself, it should not be kept as the choice of the person (%q, %v)", v, err)
	}
	if err := settled(); err != nil { // the video is above the keyboard now
		return err
	}
	if err := tap(0.8); err != nil {
		return err
	}
	if err := see("a tap beside the field", away); err != nil {
		return err
	}
	if err := late("the keyboard closed", closed); err != nil { // the video is where the keys were
		return err
	}
	if v, err := evaluateAwait(ctx, cdp, `window.y2LateTaps.end()`); err != nil || v != "bar: dropped, beside it: taken" {
		return fmt.Errorf("[auto keyboard] after the clipboard row of the bar came or went, a tap on the bar should be dropped, and only that (%q, %v)", v, err)
	}
	fmt.Println("  ✔ [auto keyboard] after the clipboard row came or went, a tap on the bar is dropped, one beside it is not")

	if err := settled(); err != nil {
		return err
	}
	if err := tap(0.2); err != nil {
		return err
	}
	if err := see("into the field again", opened); err != nil {
		return err
	}
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		if err := key(typ); err != nil {
			return err
		}
	}
	if err := see("a key of a physical keyboard closed it", closed); err != nil {
		return err
	}
	if err := settled(); err != nil {
		return err
	}
	for _, x := range []float64{0.8, 0.2} {
		if err := tap(x); err != nil {
			return err
		}
	}
	if err := quiet("with a physical keyboard in use it stays closed", `notebook switch`, 1500*time.Millisecond); err != nil {
		return err
	}
	_, err = evaluate(ctx, cdp, `document.getElementById('nb-auto').click(), 'ok'`)
	if err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	for _, x := range []float64{0.8, 0.2} {
		if err := tap(x); err != nil {
			return err
		}
	}
	return quiet("switched off, the host says nothing again", `(text_field|notebook switch)`, time.Second)
}
