package main

// What protects the person on the keyboard with the places of a Mac's keys (the default), in a wide window: two fingers
// and the Fn page, password fields and the lock screen, the key map while a modifier is locked and on keys without a
// Caps Lock, and taps aimed at keys that the host has just changed.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

func macKeysGuards(ctx context.Context, cdp *client, lines <-chan string) error {
	js := func(expr string) (string, error) { return evaluate(ctx, cdp, expr) }
	press := func(code string) string { return code + ":down " + code + ":up" }
	want := func(name, sent string, do func() error) error {
		got, err := sentBy(ctx, lines, 250*time.Millisecond, do)
		if err != nil {
			return fmt.Errorf("[mac] %s: %w", name, err)
		}
		if got != sent {
			return fmt.Errorf("[mac] %s: sent %q, want %q", name, got, sent)
		}
		fmt.Printf("  ✔ [mac] %s\n", name)
		return nil
	}
	is := func(name, expr, want string) error {
		got, err := js(expr)
		if err != nil {
			return fmt.Errorf("[mac] %s: %w", name, err)
		}
		if got != want {
			return fmt.Errorf("[mac] %s: %q, want %q", name, got, want)
		}
		fmt.Printf("  ✔ [mac] %s\n", name)
		return nil
	}
	tap := func(ids ...string) error {
		for _, id := range ids {
			x, y, err := padKeyPoint(ctx, cdp, id)
			if err != nil {
				return err
			}
			if err := quickTap(ctx, cdp, x, y); err != nil {
				return err
			}
			time.Sleep(40 * time.Millisecond)
		}
		return nil
	}

	// Fn held by one finger (1) and a key by another (2); Fn is let go first
	fx, fy, err := padKeyPoint(ctx, cdp, "p-fn")
	if err != nil {
		return err
	}
	var kx, ky float64
	both := func(held func() error) error { // Fn, Delete with another finger until held returns, then Fn let go
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {fx, fy}}); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		if kx, ky, err = padKeyPoint(ctx, cdp, "k-Delete"); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {fx, fy}, 2: {kx, ky}}); err != nil {
			return err
		}
		if err := held(); err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{1: {fx, fy}}); err != nil { // the one that lifts
			return err
		}
		time.Sleep(60 * time.Millisecond)
		return nil
	}
	lift := func() error { return touches(ctx, cdp, "touchEnd", map[int][2]float64{}) }
	if err := want("Fn held for Delete and let go first: Delete, and the letters are back", press("Delete")+", "+press("Backspace"), func() error {
		if err := both(func() error { time.Sleep(60 * time.Millisecond); return nil }); err != nil {
			return err
		}
		if err := lift(); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		return tap("k-Backspace")
	}); err != nil {
		return err
	}
	drainLines(ctx, lines, 150*time.Millisecond)
	if err := both(func() error { // (a busy page begins later)
		return expect(ctx, lines, []check{{"[mac] Delete held begins to repeat", keyEcho("Delete", "down", "")}})
	}); err != nil {
		return err
	}
	if err := want("Delete held until it repeats: it stops when Fn is let go (the key says Backspace then)", "", func() error {
		time.Sleep(300 * time.Millisecond)
		return lift()
	}); err != nil {
		return err
	}

	// Password fields and the lock screen: every key is only that key, also on the Fn page
	scene := func(s string) error {
		_, err := js(fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: %q}), 'ok'`, s))
		time.Sleep(100 * time.Millisecond)
		return err
	}
	const warned = `String(!document.getElementById('toast').hidden && document.getElementById('toast').textContent.includes('Caps Lock'))`
	// The page says that Caps Lock may be on after every other press (how often the checks before pressed it does not matter)
	var said []string
	for i := 0; i < 2 || said[i-1] == "true"; i++ { // it ends with Caps Lock off
		if i == 4 {
			return fmt.Errorf("[mac] Caps Lock in a password field: the notice came %v", said)
		}
		if err := tap("k-CapsLock"); err != nil {
			return err
		}
		if _, err := js(`document.getElementById('toast').hidden = true, 'ok'`); err != nil {
			return err
		}
		if err := scene("password"); err != nil {
			return err
		}
		v, err := js(warned)
		if err != nil {
			return err
		}
		said = append(said, v)
		if err := scene("normal"); err != nil {
			return err
		}
	}
	if said[0] == said[1] {
		return fmt.Errorf("[mac] Caps Lock in a password field: the notice came %v", said)
	}
	fmt.Println("  ✔ [mac] a password field after Caps Lock was left on: a notice; not after it was pressed again")
	for _, s := range []string{"password", "locked"} {
		if err := scene(s); err != nil {
			return err
		}
		if err := want(s+": a slide on the keys is the key where it began; Fn and Home are keys; no words",
			press("KeyT")+", "+press("Home")+", "+press("KeyA"), func() error {
				time.Sleep(700 * time.Millisecond) // (a slide right after a key is typing in any case)
				x, y, err := padKeyPoint(ctx, cdp, "k-KeyT")
				if err != nil {
					return err
				}
				if err := padSlide(ctx, cdp, 1, x, y, 60, 20); err != nil {
					return err
				}
				return tap("p-fn", "k-Home", "p-abc", "k-KeyA")
			}); err != nil {
			return err
		}
		if err := is(s+": nothing is suggested", `[...document.querySelectorAll('#nb-sug .sug')].map((b) => b.textContent).join('')`, ""); err != nil {
			return err
		}
		if err := scene("normal"); err != nil {
			return err
		}
	}

	// The key map: a locked modifier is let go when it changes; keys without a Caps Lock have the rest of it
	set := func(place, act string) string {
		return fmt.Sprintf(`(() => { const s = document.querySelector('#map-keys select[data-place=%s]'); s.value = %q; s.dispatchEvent(new Event('change')); return 'ok'; })()`, place, act)
	}
	choose := func(keys string) error {
		_, err := js(fmt.Sprintf(`(() => { const s = document.getElementById('nb-keys'); s.value = %q; s.dispatchEvent(new Event('change')); return 'ok'; })()`, keys))
		time.Sleep(200 * time.Millisecond)
		return err
	}
	if _, err := js(`document.getElementById('map-open').click(), 'ok'`); err != nil {
		return err
	}
	cx, cy, err := padKeyPoint(ctx, cdp, "m-ctrl")
	if err != nil {
		return err
	}
	if err := doubleTap(ctx, cdp, [2]float64{cx, cy}, [2]float64{cx, cy}); err != nil {
		return err
	}
	if err := is("two taps lock Control", `document.querySelector('#nb-kbd button[data-id="m-ctrl"]').dataset.state`, "locked"); err != nil {
		return err
	}
	drainLines(ctx, lines, 150*time.Millisecond)
	if _, err := js(set("alt", "meta")); err != nil { // (Option and Command swapped)
		return err
	}
	if err := expect(ctx, lines, []check{{"[mac] a locked Control is let go when the special keys change",
		regexp.MustCompile(`^SELFTEST keyrow modifiers cleared reason=special keys changed$`)}}); err != nil {
		return err
	}
	if _, err := js(`document.getElementById('map-swap-caps').click(), 'ok'`); err != nil {
		return err
	}
	if err := choose("full"); err != nil {
		return err
	}
	if err := want("the full keyboard: Option and Command stay swapped, Control stays Control",
		"MetaLeft:down "+press("KeyC")+" MetaLeft:up, ControlLeft:down "+press("KeyC")+" ControlLeft:up",
		func() error { return tap("m-alt@meta", "k-KeyC", "m-ctrl", "k-KeyC") }); err != nil {
		return err
	}
	if state, err := js(`document.getElementById('map-state').textContent`); err != nil || !strings.Contains(state, "Control stays as it is") {
		return fmt.Errorf("[mac] the panel of the special keys says %q (%v), want what these keys cannot have", state, err)
	}
	fmt.Println("  ✔ [mac] and the panel says so")
	if _, err := js(`document.getElementById('map-reset').click(), 'ok'`); err != nil {
		return err
	}
	if err := choose("auto"); err != nil {
		return err
	}

	// Another OS: the keys under the fingers are others, and a touch right then was aimed at the ones before
	host := func(platform string) string {
		return fmt.Sprintf(`window.__y2SelftestControl({type: 'helper', connected: true, platform: %q, capabilities: []})`, platform)
	}
	touch := `(() => { const b = document.querySelector('#nb-kbd button[data-id=k-KeyA]'), r = b.getBoundingClientRect();
	  for (const t of ['pointerdown', 'pointerup']) b.dispatchEvent(new PointerEvent(t, { bubbles: true, cancelable: true, pointerType: 'touch', pointerId: 77, clientX: r.left + 5, clientY: r.top + 5 }));
	  return 'ok'; })()`
	if err := want("the host's OS changed: a touch right then does nothing", "", func() error {
		_, err := js(`(` + host("windows") + `, ` + touch + `)`)
		return err
	}); err != nil {
		return err
	}
	if err := is("the panel of the special keys is for the new OS", `document.getElementById('map-state').textContent`, "For Windows hosts"); err != nil {
		return err
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := js(host("linux-wayland")); err != nil {
		return err
	}
	time.Sleep(time.Second)
	if err := want("and after a moment it is a key again", press("KeyA"), func() error {
		_, err := js(`(` + host("linux-wayland") + `, ` + touch + `)`) // (the same host again changes nothing)
		return err
	}); err != nil {
		return err
	}
	_, err = js(`localStorage.removeItem('y2-remote.notebook.map.linux'), localStorage.removeItem('y2-remote.notebook.keys.wide'), document.getElementById('map-back').click(), 'ok'`)
	return err
}
