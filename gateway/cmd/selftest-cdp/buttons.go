package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// runButtons checks the person's own shortcut buttons (web/shortcuts.js): none at first; one made from an example and one
// of the modifiers alone send their keys when tapped, in the order of a real keyboard; eight of them fit; and removed,
// the bar is as before.
func runButtons(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the person's own shortcut buttons")
	type geom struct {
		Shown                  bool
		Names                  []string
		HudH, BarB, BarR, W, H float64
		PanelScrolls, FormGone bool
		Kept                   string
	}
	look := func() (g geom, err error) {
		v, err := evaluate(ctx, cdp, `(() => { const b = document.getElementById('sc-bar'), r = b.getBoundingClientRect(), p = document.getElementById('hud-details');
		  return JSON.stringify({Shown: !b.hidden && r.height > 0, Names: [...b.children].map((e) => e.textContent), HudH: document.getElementById('hud-bar').offsetHeight,
		    BarB: r.bottom, BarR: r.right, W: innerWidth, H: innerHeight, PanelScrolls: p.scrollHeight > p.clientHeight + 1,
		    FormGone: document.getElementById('sc-form').offsetHeight === 0, Kept: localStorage.getItem('y2-remote.buttons') || ''}); })()`)
		if err == nil {
			err = json.Unmarshal([]byte(v), &g)
		}
		return g, err
	}
	// add fills the form and presses "Add the button"
	add := func(name, js, want string) error {
		if _, err := evaluate(ctx, cdp, `(() => { const E = (id) => document.getElementById(id); `+js+` E('sc-add').click(); return 'ok'; })()`); err != nil {
			return err
		}
		return expect(ctx, lines, []check{{"[buttons] " + name, regexp.MustCompile(`^SELFTEST buttons .*` + regexp.QuoteMeta(want))}})
	}
	tap := func(i int) error {
		v, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const b = document.getElementById('sc-bar').children[%d]; b.scrollIntoView({block: 'nearest', inline: 'nearest'});
		  const r = b.getBoundingClientRect(); return JSON.stringify([r.left + r.width / 2, r.top + r.height / 2]); })()`, i))
		if err != nil {
			return err
		}
		var p [2]float64
		if err := json.Unmarshal([]byte(v), &p); err != nil {
			return fmt.Errorf("[buttons] no button %d (%s)", i, v)
		}
		return tapAt(ctx, cdp, p[0], p[1])
	}

	before, err := look()
	if err != nil {
		return err
	}
	if before.Shown || before.Kept != "" {
		return fmt.Errorf("[buttons] there should be none at first: %+v", before)
	}
	if err := openHudTab(ctx, cdp, "buttons"); err != nil {
		return err
	}
	if err := add("log out, from the examples", `E('sc-example').value = '7'; E('sc-example').dispatchEvent(new Event('change'));`,
		`{"codes":["ControlLeft","AltLeft","Delete"]`); err != nil {
		return err
	}
	if err := add("Super alone, without a name", `E('sc-mods').querySelector('[value=MetaLeft]').checked = true;`, `{"codes":["MetaLeft"],"name":""}`); err != nil {
		return err
	}
	if err := closeHud(ctx, cdp); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := tap(0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[buttons] Ctrl+Alt+Delete: Ctrl", keyEcho("ControlLeft", "down", "ctrl")},
		{"[buttons] Ctrl+Alt+Delete: Alt", keyEcho("AltLeft", "down", "ctrl,alt")},
		{"[buttons] Ctrl+Alt+Delete: the key", keyEcho("Delete", "down", "ctrl,alt")},
		{"[buttons] Ctrl+Alt+Delete: nothing stays pressed", keyEcho("ControlLeft", "up", "")},
	}); err != nil {
		return err
	}
	if err := tap(1); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[buttons] Super alone (press)", regexp.MustCompile(`^SELFTEST echo KEY MetaLeft down `)},
		{"[buttons] Super alone (release)", keyEcho("MetaLeft", "up", "")},
	}); err != nil {
		return err
	}
	// A modifier that is on "once" in the key row goes with the button, and is off after it
	keyrow := func() error {
		_, err := evaluate(ctx, cdp, `document.getElementById('keyrow-on').click(), 'ok'`)
		time.Sleep(300 * time.Millisecond)
		return err
	}
	if err := keyrow(); err != nil {
		return err
	}
	allowShiftUp = true // its press is sent, too
	defer func() { allowShiftUp = false }()
	if err := tapRowButton(ctx, cdp, "shift", 60*time.Millisecond); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[buttons] Shift in the key row: once", regexp.MustCompile(`^SELFTEST keyrow shift once$`)}}); err != nil {
		return err
	}
	if err := tap(0); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[buttons] Shift goes with the button", keyEcho("Delete", "down", "shift,ctrl,alt")},
		{"[buttons] nothing stays pressed", regexp.MustCompile(`^SELFTEST echo KEY \w+ up mods=\[\] `)},
	}); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `String(document.querySelectorAll('#keyrow [data-state=once], #keyrow [data-state=locked]').length)`); err != nil || v != "0" {
		return fmt.Errorf("[buttons] Shift is still on in the key row after the button (%s, %v)", v, err)
	}
	if err := keyrow(); err != nil {
		return err
	}

	if err := openHudTab(ctx, cdp, "buttons"); err != nil {
		return err
	}
	for i := 0; i < 6; i++ {
		if err := add(fmt.Sprintf("button %d", i+3), fmt.Sprintf(`E('sc-key').value = 'F%d'; E('sc-name').value = 'A long name %d and more';`, i+1, i+3), fmt.Sprintf(`"codes":["F%d"]`, i+1)); err != nil {
			return err
		}
	}
	time.Sleep(300 * time.Millisecond)
	g, err := look()
	if err != nil {
		return err
	}
	if len(g.Names) != 8 || !g.Shown || !g.FormGone || g.PanelScrolls || g.BarR > g.W+1 || g.BarB > g.H+1 {
		return fmt.Errorf("[buttons] eight buttons do not fit, or one more can be made: %+v", g)
	}
	if !strings.Contains(g.Names[0], "Ctrl+Alt+Del") || g.Names[1] != "Super" {
		return fmt.Errorf("[buttons] a button with a name should show its keys, too: %q", g.Names)
	}
	fmt.Printf("  ✔ [buttons] eight fit (%.0fx%.0f, the bar is %.0f px higher)\n", g.W, g.H, g.HudH-before.HudH)
	if hudShots != "" {
		if err := saveShot(ctx, cdp, filepath.Join(hudShots, "buttons-eight.png")); err != nil {
			return err
		}
	}

	if _, err := evaluate(ctx, cdp, `(() => { for (let b; (b = document.querySelector('#sc-list button:last-child'));) b.click(); return 'ok'; })()`); err != nil {
		return err
	}
	if err := closeHud(ctx, cdp); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if g, err = look(); err != nil {
		return err
	}
	if g.Shown || g.HudH != before.HudH {
		return fmt.Errorf("[buttons] removed, the bar should be as before: %+v, before %+v", g, before)
	}
	fmt.Println("  ✔ [buttons] removed, the bar is as before")
	_, err = evaluate(ctx, cdp, `localStorage.removeItem('y2-remote.buttons'), 'ok'`)
	drainLines(ctx, lines, 300*time.Millisecond)
	return err
}
