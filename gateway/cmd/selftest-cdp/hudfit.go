package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// hudShots is a directory for screenshots of the HUD fit check (-hud-shots; empty: none).
var hudShots string

// hudSize is a screen the HUD panel must fit on without scrolling.
type hudSize struct {
	name   string
	w, h   int
	mobile bool
	kbH    int // a simulated software keyboard this many pixels high (0: none)
	ja     bool
}

// hudSizes: an iPhone held upright and sideways, upright with the iOS keyboard (F1), a folding phone opened fully,
// half folded with the keyboard on the lower half, its narrowest and lowest windows, and a small desktop window. The
// phones once more in Japanese, whose texts have other lengths.
var hudSizes = []hudSize{
	{"iphone-portrait", 390, 844, true, 0, false},
	{"iphone-landscape", 844, 390, true, 0, false},
	{"iphone-portrait-keyboard", 390, 844, true, 336, false},
	{"duo-open", 816, 902, true, 0, false},
	{"duo-half-folded-keyboard", 816, 902, true, 451, false},
	{"duo-low", 951, 368, true, 0, false},
	{"desktop-small", 800, 600, false, 0, false},
	{"duo-narrow", 382, 830, true, 0, false},
	{"duo-narrow-ja", 382, 830, true, 0, true},
	{"duo-open-ja", 816, 902, true, 0, true},
	{"duo-half-folded-keyboard-ja", 816, 902, true, 451, true},
	{"iphone-landscape-ja", 844, 390, true, 0, true},
	{"iphone-portrait-ja", 390, 844, true, 0, true},
}

// longNoticesJS shows the longest texts that stay on the screen: the notice about an elevated window and the banner of
// a settings change that could not be reverted, and the status line of a connection being prepared (hide: takes them
// away again). It returns the ids of those that leave the screen or are cut off.
const longNoticesJS = `((show) => {
  window.__y2SelftestControl({type: 'input_blocked', active: show});
  window.__y2SelftestTrial(show ? {remaining_ms: 0, revert_failed: true} : null);
  return JSON.stringify(['input-blocked', 'settings-trial'].filter((id) => {
    const e = document.getElementById(id), b = e.getBoundingClientRect();
    if (!show) return !e.hidden;
    return e.hidden || b.left < 0 || b.top < 0 || b.right > innerWidth || b.bottom > innerHeight ||
      e.scrollWidth > e.clientWidth + 1 || e.scrollHeight > e.clientHeight + 1;
  }));
})(%t)`

// checkLongNotices checks that the long notices fit on the screen with the panel closed.
func checkLongNotices(ctx context.Context, cdp *client, s hudSize) error {
	if err := closeHud(ctx, cdp); err != nil {
		return err
	}
	for _, show := range []bool{true, false} {
		v, err := evaluate(ctx, cdp, fmt.Sprintf(longNoticesJS, show))
		if err != nil {
			return err
		}
		if v != "[]" {
			return fmt.Errorf("[HUD tabs] %s: the long notices (shown: %t) do not fit or stay: %s", s.name, show, v)
		}
		if show && hudShots != "" {
			time.Sleep(200 * time.Millisecond)
			if err := saveShot(ctx, cdp, filepath.Join(hudShots, s.name+"-notices.png")); err != nil {
				return err
			}
		}
	}
	fmt.Printf("  ✔ [HUD tabs] %s: the long notices are on the screen with their whole text\n", s.name)
	return nil
}

// statusMarksJS shows every mark of the status line, with the longest texts, and returns those that are not seen whole
// where they begin and end (at the side of the video the line wraps instead).
const statusMarksJS = `(() => {
  const $ = (id) => document.getElementById(id), marks = { 'st-alert': 'The keyboard layout of the host is not the one that is set here: ABCDEFGHIJKLMNOPQRSTUVWXYZ',
    'st-blocked': '', 'st-scene': 'Password field: send with "Key input", as the host does not take a text there', 'st-sound': '' };
  if ($('hud').dataset.layout === 'side') return 'ok side';
  const was = Object.keys(marks).map((id) => [$(id), $(id).hidden, $(id).textContent]), high = $('hud-status').offsetHeight, bad = [];
  for (const [e] of was) { e.hidden = false; if (marks[e.id]) e.textContent = marks[e.id]; }
  for (const id of [...Object.keys(marks), 'st-conn']) {
    const r = $(id).getBoundingClientRect();
    for (const x of [r.left + 3, id === 'st-conn' ? r.left + 20 : r.right - 3]) {
      const hit = document.elementFromPoint(x, r.top + r.height / 2);
      if (r.width < 28 || !hit || !$(id).contains(hit)) bad.push(id + ' at ' + Math.round(x) + ', ' + Math.round(r.width) + ' wide');
    }
  }
  if ($('hud-status').offsetHeight !== high) bad.push('the line is ' + $('hud-status').offsetHeight + ' high, not ' + high);
  for (const [e, hidden, text] of was) { e.hidden = hidden; e.textContent = text; }
  return bad.join('; ') || 'ok ' + $('hud').dataset.layout; })()`

// checkStatusMarks checks that no mark of the status line is cut off by the others.
func checkStatusMarks(ctx context.Context, cdp *client, s hudSize) error {
	v, err := evaluate(ctx, cdp, statusMarksJS)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(v, "ok ") {
		return fmt.Errorf("[HUD tabs] %s: marks of the status line are not seen: %s", s.name, v)
	}
	fmt.Printf("  ✔ [HUD tabs] %s: every mark of the status line is seen (%s)\n", s.name, v)
	return nil
}

// setHudLang chooses the display language on the device ("auto" is the one the checks run in).
func setHudLang(ctx context.Context, cdp *client, lang string) error {
	_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.getElementById('lang-select');
	  if (s.value !== '%s') { s.value = '%s'; s.dispatchEvent(new Event('change')); } return 'ok'; })()`, lang, lang))
	return err
}

// hudFitJS measures the HUD with its panel open: whether the HUD, the panel or the shown tab scroll (either way),
// which controls of the tab are cut off (outside the panel, the visible area or the screen), and the tab shown.
const hudFitJS = `((visH) => {
  const hud = document.getElementById('hud'), d = document.getElementById('hud-details');
  const panel = [...d.querySelectorAll('.tab')].find((p) => !p.hidden);
  const over = (e) => e.scrollHeight > e.clientHeight + 1 || e.scrollWidth > e.clientWidth + 1;
  const r = (e) => e.getBoundingClientRect();
  const dr = r(d), hr = r(hud);
  const ctrls = [...panel.querySelectorAll('button, input, select, a, label')].filter((e) => e.getClientRects().length > 0);
  const cut = ctrls.filter((e) => { const b = r(e);
    return b.left < dr.left - 1 || b.right > dr.right + 1 || b.top < dr.top - 1 || b.bottom > dr.bottom + 1 ||
      b.top < -1 || b.bottom > visH + 1 || b.left < -1 || b.right > innerWidth + 1; })
    .concat([...panel.querySelectorAll('.label')].filter((e) => e.scrollWidth > e.clientWidth + 1)) // runs into its control
    .map((e) => e.id || e.tagName.toLowerCase() + ':' + e.textContent.trim().slice(0, 24));
  const tabs = [...document.querySelectorAll('#hud-tabs [role=tab]')].filter((b) => !b.hidden).map((b) => b.dataset.tab);
  const shownHidden = [...hud.querySelectorAll('[hidden]')].filter((e) => e.getClientRects().length > 0).map((e) => e.id || e.tagName.toLowerCase());
  const tools = hud.querySelector('.tools');
  return JSON.stringify({tab: panel.dataset.tab, tabs, layout: hud.dataset.layout, float: hud.classList.contains('details-float'),
    hudScrolls: over(hud), panelScrolls: over(d), tabScrolls: over(panel), barScrolls: over(tools), shownHidden, cut, controls: ctrls.length,
    rows: [...panel.children].filter((e) => e.getClientRects().length > 0).map((e) => Math.round(r(e).height)), needs: d.scrollHeight - d.clientHeight,
    hud: [hr.left, hr.top, hr.width, hr.height].map(Math.round), panel: [dr.left, dr.top, dr.width, dr.height].map(Math.round)});
})(%d)`

type hudFit struct {
	Tab          string    `json:"tab"`
	Tabs         []string  `json:"tabs"`
	Layout       string    `json:"layout"`
	Float        bool      `json:"float"`
	HudScrolls   bool      `json:"hudScrolls"`
	PanelScrolls bool      `json:"panelScrolls"`
	TabScrolls   bool      `json:"tabScrolls"`
	BarScrolls   bool      `json:"barScrolls"`
	ShownHidden  []string  `json:"shownHidden"`
	Cut          []string  `json:"cut"`
	Controls     int       `json:"controls"`
	Hud          []float64 `json:"hud"`
	Panel        []float64 `json:"panel"`
	Rows         []float64 `json:"rows"`  // the heights of the tab's rows, and
	Needs        float64   `json:"needs"` // how much the panel is too low for them
}

// inSettingsTab: the panels that a button of the Settings tab opens in its place, and the button.
var inSettingsTab = map[string]string{"gestures": "gest-open", "buttons": "sc-open", "keymap": "map-open"}

// openHudTab opens the HUD panel (if closed) and shows tab t, with taps like a finger.
func openHudTab(ctx context.Context, cdp *client, t string) error {
	closed, err := evaluate(ctx, cdp, `String(document.getElementById('hud-details').hidden)`)
	if err != nil {
		return err
	}
	if closed == "true" {
		if err := tapElement(ctx, cdp, "hud-more"); err != nil {
			return err
		}
	}
	btn := "tab-btn-" + t
	if inSettings := inSettingsTab[t]; inSettings != "" {
		if err := tapElement(ctx, cdp, "tab-btn-settings"); err != nil {
			return err
		}
		time.Sleep(200 * time.Millisecond)
		btn = inSettings
	}
	if err := tapElement(ctx, cdp, btn); err != nil {
		return err
	}
	got, err := evaluate(ctx, cdp, `(() => { const p = [...document.querySelectorAll('#hud-details .tab')].find((e) => !e.hidden);
	  return document.getElementById('hud-details').hidden ? 'closed' : (p ? p.dataset.tab : 'none'); })()`)
	if err != nil {
		return err
	}
	if got != t {
		at, _ := evaluate(ctx, cdp, `['hud-more', '`+btn+`'].map((id) => { const r = document.getElementById(id).getBoundingClientRect();
		  const e = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
		  return id + ' at ' + Math.round(r.left) + ',' + Math.round(r.top) + ' ' + Math.round(r.width) + 'x' + Math.round(r.height) + ' under ' + (e ? e.id || e.tagName : 'nothing'); }).join('; ')`)
		return fmt.Errorf("[HUD tabs] tapping the %s tab shows %q (details closed before: %s; %s)", t, got, closed, at)
	}
	return nil
}

// cutRowsJS returns the indexes (among the shown tab's rows) of the rows cut off with "…".
const cutRowsJS = `(() => { const p = [...document.querySelectorAll('#hud-details .tab')].find((e) => !e.hidden);
  const rows = [...p.children];
  return JSON.stringify(rows.map((r, i) => (r.tagName === 'DIV' && !r.classList.contains('clip') && !r.classList.contains('acts') &&
    r.getClientRects().length > 0 && r.scrollWidth > r.clientWidth + 1) ? i : -1).filter((i) => i >= 0)); })()`

// pressRowJS presses the shown tab's row i (on its left edge, where there is text and no control).
const pressRowJS = `((i) => { const p = [...document.querySelectorAll('#hud-details .tab')].find((e) => !e.hidden);
  const r = p.children[i]; r.dispatchEvent(new MouseEvent('click', {bubbles: true}));
  return String(r.classList.contains('open')); })(%d)`

// checkOpenRows presses each row of the shown tab that is cut off with "…": it must show its whole text (no longer cut
// off) and the tab must still fit; pressing it again closes it (added 2026-12-22).
func checkOpenRows(ctx context.Context, cdp *client, s hudSize, t string, visH int) error {
	v, err := evaluate(ctx, cdp, cutRowsJS)
	if err != nil {
		return err
	}
	var idx []int
	if err := json.Unmarshal([]byte(v), &idx); err != nil {
		return fmt.Errorf("cannot list the cut-off rows: %s", v)
	}
	for _, i := range idx {
		if open, err := evaluate(ctx, cdp, fmt.Sprintf(pressRowJS, i)); err != nil || open != "true" {
			return fmt.Errorf("[HUD tabs] %s, tab %s: pressing the cut-off row %d did not open it (%s, %v)", s.name, t, i, open, err)
		}
		time.Sleep(200 * time.Millisecond)
		v, err := evaluate(ctx, cdp, fmt.Sprintf(hudFitJS, visH))
		if err != nil {
			return err
		}
		var f hudFit
		if err := json.Unmarshal([]byte(v), &f); err != nil {
			return fmt.Errorf("cannot measure the HUD: %s", v)
		}
		still, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const p = [...document.querySelectorAll('#hud-details .tab')].find((e) => !e.hidden);
		  const r = p.children[%d]; return String(r.scrollWidth > r.clientWidth + 1 || r.scrollHeight > r.clientHeight + 1); })()`, i))
		if err != nil {
			return err
		}
		if f.HudScrolls || f.PanelScrolls || f.TabScrolls || len(f.Cut) > 0 || still == "true" {
			return fmt.Errorf("[HUD tabs] %s %dx%d, tab %s: with row %d opened the tab does not fit or the row is still cut off (%s): %+v", s.name, s.w, s.h, t, i, still, f)
		}
		if open, err := evaluate(ctx, cdp, fmt.Sprintf(pressRowJS, i)); err != nil || open != "false" {
			return fmt.Errorf("[HUD tabs] %s, tab %s: pressing the opened row %d again did not close it (%s, %v)", s.name, t, i, open, err)
		}
		time.Sleep(150 * time.Millisecond)
	}
	if len(idx) > 0 {
		fmt.Printf("    %d cut-off row(s) of the %s tab open to their whole text and the tab still fits\n", len(idx), t)
	}
	return nil
}

// selectTab shows tab t of the HUD panel without opening or closing the panel (a click from the page, so it also works
// while the panel is closed; for controls that are used by the page's script rather than tapped).
func selectTab(ctx context.Context, cdp *client, t string) error {
	_, err := evaluate(ctx, cdp, fmt.Sprintf(`(document.getElementById('tab-btn-%s').click(), 'ok')`, t))
	return err
}

// closeHud closes the HUD panel if it is open.
func closeHud(ctx context.Context, cdp *client) error {
	open, err := evaluate(ctx, cdp, `String(!document.getElementById('hud-details').hidden)`)
	if err != nil || open != "true" {
		return err
	}
	return tapElement(ctx, cdp, "hud-more")
}

// runHudFit checks that every tab of the HUD panel fits without scrolling on each of hudSizes (2026-12-21: the panel is
// split into tabs so that it never scrolls inside the HUD), and that the last tab is remembered.
func runHudFit(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- HUD tabs: every tab fits without scrolling")
	if hudShots != "" {
		if err := os.MkdirAll(hudShots, 0o700); err != nil {
			return err
		}
	}
	for _, s := range hudSizes {
		if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": s.w, "height": s.h, "deviceScaleFactor": 2, "mobile": s.mobile}); err != nil {
			return err
		}
		if err := setHudLang(ctx, cdp, map[bool]string{true: "ja", false: "auto"}[s.ja]); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		visH := s.h
		if s.kbH > 0 {
			// The input field takes the focus (the keyboard button would open the keyboard used last: the checks before
			// used the own one); then a shorter visible area, as the iOS keyboard makes
			if _, err := evaluate(ctx, cdp, `document.getElementById('sink').focus(), 'ok'`); err != nil {
				return err
			}
			if _, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestKeyboard(%d)`, s.kbH)); err != nil {
				return err
			}
			visH = s.h - s.kbH
		}
		var tabs []string
		for i := 0; ; i++ {
			t := "status"
			if i > 0 {
				if i >= len(tabs) {
					break
				}
				t = tabs[i]
			}
			if err := openHudTab(ctx, cdp, t); err != nil {
				return err
			}
			if t == "buttons" { // with the items of the touch bar, which is off in some of the tests (the choice is not kept)
				if _, err := evaluate(ctx, cdp, `document.getElementById('tb-on').checked || document.getElementById('tb-on').click(), localStorage.removeItem('y2-remote.notebook.bar'), 'ok'`); err != nil {
					return err
				}
			}
			if s.kbH > 0 {
				// The panel button blurs nothing, but re-apply the keyboard in case the layout was redone without it
				if _, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestKeyboard(%d)`, s.kbH)); err != nil {
					return err
				}
			}
			time.Sleep(250 * time.Millisecond)
			v, err := evaluate(ctx, cdp, fmt.Sprintf(hudFitJS, visH))
			if err != nil {
				return err
			}
			var f hudFit
			if err := json.Unmarshal([]byte(v), &f); err != nil {
				return fmt.Errorf("cannot measure the HUD: %s", v)
			}
			if i == 0 {
				tabs = append(f.Tabs, "gestures", "buttons", "keymap") // opened from the Settings tab, the last one
			}
			fmt.Printf("  %s %dx%d keyboard %d, tab %s: placement %s (floating %v), HUD %v, panel %v, %d controls\n",
				s.name, s.w, s.h, s.kbH, f.Tab, f.Layout, f.Float, f.Hud, f.Panel, f.Controls)
			if hudShots != "" {
				if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("%s-%s.png", s.name, t))); err != nil {
					return err
				}
			}
			if f.Tab != t || f.HudScrolls || f.PanelScrolls || f.TabScrolls || f.BarScrolls || len(f.ShownHidden) > 0 || len(f.Cut) > 0 || f.Controls == 0 {
				return fmt.Errorf("[HUD tabs] %s %dx%d (keyboard %d), tab %s does not fit: %+v", s.name, s.w, s.h, s.kbH, t, f)
			}
			if err := checkOpenRows(ctx, cdp, s, t, visH); err != nil {
				return err
			}
		}
		if len(tabs) < 3 {
			return fmt.Errorf("[HUD tabs] %s: only the tabs %v are shown", s.name, tabs)
		}
		fmt.Printf("  ✔ [HUD tabs] %s %dx%d%s: the bar and the tabs %s fit without scrolling, no control is cut off and no hidden one shows\n",
			s.name, s.w, s.h, map[bool]string{true: fmt.Sprintf(" with a %d px keyboard", s.kbH), false: ""}[s.kbH > 0], strings.Join(tabs, ", "))
		if err := checkStatusMarks(ctx, cdp, s); err != nil {
			return err
		}
		if s.ja {
			if err := checkLongNotices(ctx, cdp, s); err != nil {
				return err
			}
		}
		if s.kbH > 0 {
			// Close the keyboard with its button, as a user does (the input field loses the focus and the client
			// releases what is pressed: wait for that, so that it is not taken for input by the checks after this)
			if _, err := evaluate(ctx, cdp, `window.__y2SelftestKeyboard(0)`); err != nil {
				return err
			}
			if err := tapElement(ctx, cdp, "kbd-toggle"); err != nil {
				return err
			}
			if err := expect(ctx, lines, []check{
				{"[HUD tabs] the keyboard button closed the keyboard", regexp.MustCompile(`^SELFTEST keyboard closed$`)},
			}); err != nil {
				return err
			}
			// The release on blur may come (not every time); skip what comes in the next moment
			drainLines(ctx, lines, 800*time.Millisecond)
		}
	}

	// The last tab is remembered on the device (the Settings tab was the last one opened above)
	saved, err := evaluate(ctx, cdp, `localStorage.getItem('y2-remote.hud.tab')`)
	if err != nil {
		return err
	}
	if saved != "settings" {
		return fmt.Errorf("[HUD tabs] the last tab saved on the device is %q, want settings", saved)
	}
	fmt.Println("  ✔ [HUD tabs] the last tab opened is saved on the device")

	// Back to an upright phone, the panel closed on the Status tab
	if err := setHudLang(ctx, cdp, "auto"); err != nil {
		return err
	}
	if err := openHudTab(ctx, cdp, "status"); err != nil {
		return err
	}
	if err := closeHud(ctx, cdp); err != nil {
		return err
	}
	return setViewport(ctx, cdp, lines, 390, 844, "below")
}

// drainLines reads and drops the page's lines for d.
func drainLines(ctx context.Context, lines <-chan string, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-lines:
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// saveShot writes a screenshot of the page to path (0600).
func saveShot(ctx context.Context, cdp *client, path string) error {
	raw, err := cdp.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		return err
	}
	var r struct{ Data string }
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	b, err := base64.StdEncoding.DecodeString(r.Data)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}
