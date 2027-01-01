package main

import (
	"context"
	"fmt"
	"regexp"
	"time"
)

var checkAutoKbd bool // -auto-keyboard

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

	// The taps right after the keyboard opened come from the page itself: one as soon as the code that opened it is done,
	// before anything is drawn, and one in the frame in which the guard starts to count its SETTLE_MS (right after it, so
	// the time is not over yet on any machine). One from here can come seconds later on a busy machine, and then the page
	// is right to take it. The taps below are real
	if _, err := evaluate(ctx, cdp, `(() => { const log = console.log, v = document.getElementById('video');
	  const tap = (id) => { const r = v.getBoundingClientRect();
	    for (const t of ['pointerdown', 'pointerup']) v.dispatchEvent(new PointerEvent(t, { pointerType: 'touch', pointerId: id,
	      isPrimary: true, bubbles: true, cancelable: true, buttons: t === 'pointerdown' ? 1 : 0,
	      clientX: r.left + r.width * 0.8, clientY: r.top + r.height * 0.5 })); };
	  console.log = (...a) => { log(...a);
	    if (a[0] !== 'SELFTEST notebook switch=true auto') return;
	    console.log = log;
	    queueMicrotask(() => { tap(77);
	      requestAnimationFrame(() => requestAnimationFrame(() => { log('SELFTEST the keyboard is drawn'); tap(78); })); }); };
	  return 'ok'; })()`); err != nil {
		return err
	}
	if err := tap(0.2); err != nil {
		return err
	}
	if err := see("a tap into a text field", field); err != nil {
		return err
	}
	if err := see("the keyboard opened", opened); err != nil {
		return err
	}
	if err := see("a tap right after that was aimed at something else", `tap dropped: .*`); err != nil {
		return err
	}
	if err := see("the keyboard is drawn", `the keyboard is drawn`); err != nil {
		return err
	}
	if err := see("so was one as soon as it could be seen", `tap dropped: .*`); err != nil {
		return err
	}
	if err := quiet("neither was sent to the host", `(sent input button|text_field)`, 500*time.Millisecond); err != nil {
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
	if err := see("the keyboard closed", closed); err != nil {
		return err
	}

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
