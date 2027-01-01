package main

// The own keyboard with the special keys where a Mac has them (added 2027-01-01; web/softkeys.js macKeys) and what those
// keys do ("Special keys…", mapKeys). At each size, for each host OS, host layout, shape and page: nothing cut, outside,
// covered or scrolling, and every key, touched, sends what it says once. Then with real touches: Fn held and slid, the
// low half of the arrows, and the key map with what is kept of it.

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func runMacKeys(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the keyboard with the places of a Mac's keys")
	js := func(expr string) (string, error) { return evaluate(ctx, cdp, expr) }
	if _, err := js(`document.getElementById('nb-on').checked || document.getElementById('nb-on').click(), window.__y2SelftestKeysDefault('auto')`); err != nil {
		return err
	}
	for _, s := range []struct {
		w, h  int
		touch bool // touch every key at this size, too
	}{{390, 844, true}, {360, 740, false}, {669, 869, false}, {816, 902, true}, {844, 640, false}, {1194, 834, false}} {
		if err := setFold(ctx, cdp, s.w, s.h, 0); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		if err := macKeysFit(ctx, cdp, lines, s.w, s.h, s.touch); err != nil {
			return err
		}
	}
	if err := setFold(ctx, cdp, 816, 902, 0); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if err := macKeysInput(ctx, cdp, lines); err != nil {
		return err
	}
	if err := macKeysGuards(ctx, cdp, lines); err != nil {
		return err
	}
	if _, err := js(`window.__y2SelftestKeysDefault('full'), document.getElementById('nb-on').click(), 'ok'`); err != nil {
		return err
	}
	return setFold(ctx, cdp, 390, 844, 0)
}

func macKeysFit(ctx context.Context, cdp *client, lines <-chan string, w, h int, touch bool) error {
	pages := []string{"abc", "fn"}
	narrow := w < 600
	if narrow {
		pages = append(pages, "sym")
	}
	// (touched: compared with the code that the page has for the key; that a label names its code is in
	// web/test/mackeys.test.js. Modifiers and keys that are combinations are not touched here)
	letter, minW, rowH, font := math.Inf(1), math.Inf(1), math.Inf(1), math.Inf(1)
	touched, halves := 0, false
	for _, platform := range []string{"linux-wayland", "windows", "macos"} {
		for _, layout := range []string{"jp", "us"} {
			for _, kind := range []string{"mac-jp", "mac-us"} {
				for _, page := range pages {
					name := fmt.Sprintf("%dx%d %s %s, %s, page %s", w, h, platform, layout, kind, page)
					var p bigPage
					for _, ja := range []bool{true, false} {
						v, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestBig(%q, %q, %q, %v, %q)`, platform, layout, page, ja, kind))
						if err != nil {
							return err
						}
						p = bigPage{}
						if err := json.Unmarshal([]byte(v), &p); err != nil {
							return fmt.Errorf("[mac] %s: cannot draw the keys: %s", name, v)
						}
						if len(p.Wrong) > 0 {
							return fmt.Errorf("[mac] %s, Japanese %v: %s", name, ja, strings.Join(p.Wrong, "; "))
						}
						drainLines(ctx, lines, 5*time.Millisecond)
					}
					if p.Letter > 0 {
						letter = math.Min(letter, p.Letter)
					}
					minW, rowH, font = math.Min(minW, p.MinW), math.Min(rowH, p.RowH), math.Min(font, p.MinFont)
					if hudShots != "" {
						time.Sleep(100 * time.Millisecond)
						if err := os.MkdirAll(hudShots, 0o700); err != nil {
							return err
						}
						if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("mac-%dx%d-%s-%s-%s-%s.png", w, h, platform, layout, kind, page))); err != nil {
							return err
						}
					}
					v, err := evaluate(ctx, cdp, `String(!!document.querySelector('#nb-kbd .halves'))`)
					if err != nil {
						return err
					}
					halves = halves || v == "true"
					if !touch { // (that every key is under its own middle is checked above, at each size)
						continue
					}
					n, err := touchAll(ctx, cdp, lines, name, p.Keys)
					if err != nil {
						return err
					}
					touched += n
				}
			}
		}
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestBig(null)`); err != nil {
		return err
	}
	if narrow && (letter < 28 || math.IsInf(letter, 1)) {
		return fmt.Errorf("[mac] %dx%d: the letters are %.1f px wide", w, h, letter)
	}
	fmt.Printf("  ✔ [mac] %dx%d: 3 OSes, jp and us, both shapes, every page: nothing cut, outside, covered or scrolling; %d keys, touched, sent their code once; letter %.1f px, narrowest key %.1f, rows %.1f, smallest label %.1f, half arrows %v\n",
		w, h, touched, letter, minW, rowH, font, halves)
	return nil
}

// touchAll touches the keys drawn now one after the other, and compares what was sent.
func touchAll(ctx context.Context, cdp *client, lines <-chan string, name string, keys []bigKey) (int, error) {
	var wants []string
	var points [][2]float64
	for _, k := range keys {
		if k.Kind != "key" || k.Code == "" {
			continue
		}
		w := k.Code + ":down " + k.Code + ":up"
		if k.Shift {
			w = "ShiftLeft:down " + w + " ShiftLeft:up"
		}
		x, y, err := padKeyPoint(ctx, cdp, k.ID)
		if err != nil {
			return 0, err
		}
		wants, points = append(wants, w), append(points, [2]float64{x, y})
	}
	got, err := sentBy(ctx, lines, 300*time.Millisecond, func() error {
		for _, q := range points {
			if err := quickTap(ctx, cdp, q[0], q[1]); err != nil {
				return err
			}
			time.Sleep(10 * time.Millisecond)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if want := strings.Join(wants, ", "); got != want {
		return 0, fmt.Errorf("[mac] %s: its keys sent %q, want %q", name, got, want)
	}
	return len(wants), nil
}

func macKeysInput(ctx context.Context, cdp *client, lines <-chan string) error {
	press := func(code string) string { return code + ":down " + code + ":up" }
	want := func(name, sent string, do func() error) error {
		got, err := sentBy(ctx, lines, 200*time.Millisecond, do)
		if err != nil {
			return fmt.Errorf("[mac] %s: %w", name, err)
		}
		if got != sent {
			return fmt.Errorf("[mac] %s: sent %q, want %q", name, got, sent)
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
	label := func(id string) (string, error) {
		return evaluate(ctx, cdp, fmt.Sprintf(`(() => { const b = document.querySelector('#nb-kbd button[data-id=%q]'); return b ? b.textContent : 'none'; })()`, id))
	}

	// Fn: tapped, it stays; held for another finger, or slid to a key, the letters are back
	if err := want("Fn, then the left arrow is Home, and it stays until Fn again", press("Home")+", "+press("End")+", "+press("ArrowLeft"),
		func() error { return tap("p-fn", "k-Home", "k-End", "p-abc", "k-ArrowLeft") }); err != nil {
		return err
	}
	if err := want("Fn held, Backspace with another finger is Delete; Fn let go, Backspace", press("Delete")+", "+press("Backspace"), func() error {
		fx, fy, err := padKeyPoint(ctx, cdp, "p-fn")
		if err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {fx, fy}}); err != nil {
			return err
		}
		time.Sleep(150 * time.Millisecond)
		x, y, err := padKeyPoint(ctx, cdp, "k-Delete")
		if err != nil {
			return err
		}
		if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {fx, fy}, 2: {x, y}}); err != nil {
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {x, y}}); err != nil { // the one that lifts
			return err
		}
		time.Sleep(60 * time.Millisecond)
		if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		return tap("k-Backspace")
	}); err != nil {
		return err
	}

	// The up arrow is half as high as the others: the lower end of the key above it is its, too
	if v, err := evaluate(ctx, cdp, `String(!!document.querySelector('#nb-kbd .halves'))`); err != nil || v != "true" {
		return fmt.Errorf("[mac] no arrows half as high at 816x902 (%v, %v)", v, err)
	}
	if err := want("the arrows half as high, and the end of the key above the up arrow", press("ArrowUp")+", "+press("ArrowDown")+", "+press("ArrowUp"), func() error {
		if err := tap("k-ArrowUp", "k-ArrowDown"); err != nil {
			return err
		}
		x, y, err := padKeyPoint(ctx, cdp, "k-ArrowUp")
		if err != nil {
			return err
		}
		v, err := evaluate(ctx, cdp, `String(document.querySelector('#nb-kbd button[data-id=k-ArrowUp]').getBoundingClientRect().height)`)
		if err != nil {
			return err
		}
		var half float64
		if _, err := fmt.Sscan(v, &half); err != nil {
			return err
		}
		return quickTap(ctx, cdp, x, y-half/2-5)
	}); err != nil {
		return err
	}

	// The key map: one touch swaps Control and Caps Lock; labels and what is sent change together
	open := `document.getElementById('map-open').click(), document.getElementById('map-form').hidden ? 'hidden' : 'ok'`
	if v, err := evaluate(ctx, cdp, open); err != nil || v != "ok" {
		return fmt.Errorf("[mac] the panel of the special keys: %v %v", v, err)
	}
	choose := func(place, act string) error {
		_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.querySelector('#map-keys select[data-place=%s]'); s.value = %q; s.dispatchEvent(new Event('change')); return 'ok'; })()`, place, act))
		time.Sleep(150 * time.Millisecond)
		return err
	}
	click := func(id string) error {
		_, err := evaluate(ctx, cdp, fmt.Sprintf(`document.getElementById(%q).click(), 'ok'`, id))
		time.Sleep(150 * time.Millisecond)
		return err
	}
	ctrl := "ControlLeft:down " + press("KeyC") + " ControlLeft:up"
	capsKey, ctrlKey := "k-CapsLock", "m-ctrl"
	if err := want("Control, C is Ctrl+C; Caps Lock is Caps Lock", ctrl+", "+press("CapsLock"), func() error { return tap(ctrlKey, "k-KeyC", capsKey) }); err != nil {
		return err
	}
	if err := click("map-swap-caps"); err != nil {
		return err
	}
	if err := want("swapped, each does what the other did", ctrl+", "+press("CapsLock"), func() error { return tap(capsKey+"@ctrl", "k-KeyC", ctrlKey+"@caps") }); err != nil {
		return err
	}
	if a, err := label(capsKey + "@ctrl"); err != nil || a != "Ctrl" {
		return fmt.Errorf("[mac] the swapped key says %q (%v)", a, err)
	}
	kept := func(what, want string) error {
		v, err := evaluate(ctx, cdp, `(() => { const k = Object.keys(localStorage).filter((x) => x.startsWith('y2-remote.notebook.map.')); return k.map((x) => x.slice(23) + ' ' + localStorage.getItem(x)).join(); })()`)
		if err != nil {
			return err
		}
		if v != want {
			return fmt.Errorf("[mac] %s: kept %q, want %q", what, v, want)
		}
		fmt.Printf("  ✔ [mac] %s: kept on the device, for the OS of this host\n", what)
		return nil
	}
	if err := kept("the swap", `linux {"caps":"ctrl","ctrl":"caps","alt":"alt","meta":"meta","esc":"esc","tab":"tab"}`); err != nil {
		return err
	}
	if err := click("map-swap-caps"); err != nil {
		return err
	}
	if err := choose("caps", "esc"); err != nil {
		return err
	}
	if err := want("Caps Lock's key as Esc", press("Escape"), func() error { return tap(capsKey + "@esc") }); err != nil {
		return err
	}
	if err := choose("caps", "none"); err != nil {
		return err
	}
	if err := want("Caps Lock's key switched off sends nothing", press("KeyA"), func() error { return tap(capsKey+"@none", "k-KeyA") }); err != nil {
		return err
	}
	if err := choose("ctrl", "none"); err != nil {
		return err
	}
	if err := want("Control switched off as well: it moved to Caps Lock's key, so that it is not lost", ctrl, func() error { return tap(capsKey+"@ctrl", "k-KeyC") }); err != nil {
		return err
	}
	if err := click("map-reset"); err != nil {
		return err
	}
	if err := want("back to the defaults", ctrl+", "+press("CapsLock"), func() error { return tap(ctrlKey, "k-KeyC", capsKey) }); err != nil {
		return err
	}
	_, err := evaluate(ctx, cdp, `localStorage.removeItem('y2-remote.notebook.map.linux'), document.getElementById('map-back').click(), 'ok'`)
	return err
}
