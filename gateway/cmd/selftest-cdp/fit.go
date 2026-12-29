package main

import (
	"context"
	"fmt"
	"time"
)

var checkFit bool // -fit-screen

// runFit checks the size of the computer's screen with a mock helper that can change it (-fit-screen): the usual size
// until it is switched on, the shape of the page's window then, also when the device is turned and in the next
// connection, and the usual size again after it is switched off.
func runFit(ctx context.Context, cdp *client) error {
	fmt.Println("--- the size of the computer's screen")
	video := func(want string) error { // the size of the picture that is shown
		var got string
		for range 50 {
			v, err := evaluate(ctx, cdp, `(v => v.videoWidth + 'x' + v.videoHeight)(document.getElementById('video'))`)
			if err != nil {
				return err
			}
			if got = v; got == want {
				return nil
			}
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return fmt.Errorf("[fit] the picture is %s, want %s", got, want)
	}
	window := func(w, h int) error {
		_, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 2, "mobile": true})
		return err
	}
	choose := func(mode string) error {
		_, err := evaluate(ctx, cdp, `(s => { s.value = '`+mode+`'; s.dispatchEvent(new Event('change')); return ''; })(document.getElementById('fit-select'))`)
		return err
	}
	if v, err := evaluate(ctx, cdp, `document.getElementById('fit-row').hidden + ' ' + document.getElementById('fit-select').value`); err != nil || v != "false off" {
		return fmt.Errorf("[fit] the setting should be there and off (%q, %v)", v, err)
	}
	usual, err := evaluate(ctx, cdp, `(v => v.videoWidth + 'x' + v.videoHeight)(document.getElementById('video'))`)
	if err != nil {
		return err
	}
	for _, s := range []struct {
		what string
		do   func() error
		want string
	}{
		{"a phone, not switched on", func() error { return window(434, 669) }, usual},
		{"switched on", func() error { return choose("normal") }, "640x986"},
		{"turned", func() error { return window(844, 390) }, "1248x576"},
		{"turned back, with the notebook layout", func() error {
			if err := window(434, 900); err != nil {
				return err
			}
			_, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click()`)
			return err
		}, "640x728"},
		{"without it, turned again", func() error {
			if _, err := evaluate(ctx, cdp, `document.getElementById('nb-on').click()`); err != nil {
				return err
			}
			return window(844, 390)
		}, "1248x576"},
		{"larger text", func() error { return choose("large") }, "992x458"},
		{"connected again", func() error { _, err := evaluate(ctx, cdp, `document.getElementById('reconnect').click()`); return err }, "992x458"},
		{"switched off", func() error { return choose("off") }, usual},
	} {
		if err := s.do(); err != nil {
			return err
		}
		if s.what == "connected again" || s.want == usual { // it must stay so, or change back
			select {
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := video(s.want); err != nil {
			return fmt.Errorf("%s: %w", s.what, err)
		}
		fmt.Printf("  ✔ [fit] %s: %s\n", s.what, s.want)
	}
	_, err = cdp.call(ctx, "Emulation.clearDeviceMetricsOverride", nil)
	return err
}
