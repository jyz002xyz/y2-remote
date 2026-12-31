package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	checkReach bool   // -reach
	reachOnly  string // -reach-only: a regular expression for the names of the screens
)

// reachScreen is a screen on which every control of the panel must be usable, if need be after scrolling the panel.
type reachScreen struct {
	name                     string
	w, h                     int
	top, right, bottom, left int // the safe area: the notch and the home indicator
	text                     int // the size of the text in percent (0: as it is)
}

// steadyJS returns where the buttons of the bar go when the summary beside the connection state changes, or "": a button
// that moves is not under the finger that was about to press it.
const steadyJS = `(() => {
  const sum = document.getElementById('st-sum'), was = sum.textContent, tops = {};
  for (const t of ['30 fps · Linux', '9 fps · Linux', '120 fps · Windows', '']) {
    sum.textContent = t;
    tops[Math.round(document.getElementById('kbd-toggle').getBoundingClientRect().top)] = t || '(empty)';
  }
  sum.textContent = was;
  return Object.keys(tops).length === 1 ? '' : JSON.stringify(tops);
})()`

// reachScreens: an iPhone upright and sideways, in the browser (its bars take some of the height) and on the home
// screen, a small one, a folding phone open, half folded sideways and closed, and an iPad both ways and in a narrow
// window. Then larger text: "zoom" is a page shown larger, which leaves it fewer pixels; "text" enlarges only the text.
var reachScreens = []reachScreen{
	{"iphone-portrait", 393, 660, 0, 0, 0, 0, 0},
	{"iphone-portrait-home-screen", 393, 852, 59, 0, 34, 0, 0},
	{"iphone-landscape", 852, 340, 0, 59, 21, 59, 0},
	{"iphone-landscape-home-screen", 852, 393, 0, 59, 21, 59, 0},
	{"iphone-small-portrait", 375, 553, 0, 0, 0, 0, 0},
	{"iphone-small-landscape", 667, 325, 0, 0, 0, 0, 0},
	{"iphone-small-landscape-low", 400, 200, 0, 0, 0, 0, 0},
	{"folding-open", 816, 902, 0, 0, 0, 0, 0},
	{"folding-low", 951, 368, 0, 0, 0, 0, 0},
	{"folding-closed", 382, 830, 0, 0, 0, 0, 0},
	{"ipad-portrait", 820, 1106, 0, 0, 20, 0, 0},
	{"ipad-landscape", 1180, 746, 0, 0, 20, 0, 0},
	{"ipad-split", 375, 1106, 0, 0, 20, 0, 0},
	{"iphone-portrait-zoom-125", 314, 528, 0, 0, 0, 0, 0},
	{"iphone-landscape-zoom-125", 682, 272, 0, 47, 17, 47, 0},
	{"iphone-portrait-text-130", 393, 660, 0, 0, 0, 0, 130},
	{"iphone-landscape-text-130", 852, 340, 0, 59, 21, 59, 130},
	{"ipad-portrait-text-130", 820, 1106, 0, 0, 20, 0, 130},
}

// reachJS goes through the controls of the bar, the tabs and the shown tab. Each is brought into view by scrolling only
// what a finger can scroll (overflow auto or scroll), and must then be inside the safe area with nothing over its
// middle. It returns those that are not, and how far the panel had to scroll.
const reachJS = `((sa) => {
  const hud = document.getElementById('hud'), d = document.getElementById('hud-details');
  const panel = [...d.querySelectorAll('.tab')].find((p) => !p.hidden);
  const r = (e) => e.getBoundingClientRect();
  const scrolls = (e, axis) => /^(auto|scroll)$/.test(getComputedStyle(e)['overflow' + axis]);
  const all = [...hud.querySelectorAll('.tools button, #hud-tabs [role=tab]'), ...panel.querySelectorAll('button, input, select, a')]
    .filter((e) => e.getClientRects().length > 0);
  const boxes = [];
  for (let e = panel; e && e !== document.documentElement; e = e.parentElement) boxes.push(e);
  const bad = [];
  for (const e of all) {
    for (let p = e.parentElement; p && p !== document.documentElement; p = p.parentElement) {
      const b = r(e), q = r(p), bar = document.getElementById('hud-bar');
      const top = p === hud && !bar.contains(e) ? r(bar).bottom : q.top; // the bar stays at the top
      if (scrolls(p, 'Y')) p.scrollTop += b.bottom > q.bottom ? b.bottom - q.bottom + 4 : b.top < top ? b.top - top - 4 : 0;
      if (scrolls(p, 'X')) p.scrollLeft += b.right > q.right ? b.right - q.right + 4 : b.left < q.left ? b.left - q.left - 4 : 0;
    }
    const b = r(e), hit = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
    const name = e.id || e.tagName.toLowerCase() + ':' + e.textContent.trim().slice(0, 24);
    const where = [b.left, b.top, b.right, b.bottom].map(Math.round).join(',');
    // A row that is too long shows "…" in place of the control at its end, which still answers elementFromPoint
    let row = e.parentElement;
    while (row !== hud && (getComputedStyle(row).overflowX !== 'hidden' || (b.right <= r(row).right + 1 && b.left >= r(row).left - 1))) row = row.parentElement;
    if (row !== hud) {
      bad.push(name + ' is cut off by its row (' + where + ')');
    } else if (b.width < 24 && e.type !== 'checkbox') {
      bad.push(name + ' is only ' + Math.round(b.width) + ' px wide');
    } else if (b.left < sa.left - 1 || b.top < sa.top - 1 || b.right > innerWidth - sa.right + 1 || b.bottom > innerHeight - sa.bottom + 1) {
      bad.push(name + ' leaves the screen (' + where + ')');
    } else if (!hit || !(hit === e || e.contains(hit) || (hit.control && hit.control === e) || (hit.closest('label') && hit.closest('label').contains(e)))) {
      bad.push(name + ' is under ' + (hit ? hit.id || hit.tagName.toLowerCase() : 'nothing') + ' (' + where + ')');
    }
  }
  const box = boxes.find((e) => scrolls(e, 'Y') && e.scrollHeight > e.clientHeight + 1);
  let swipe = null;
  if (box) { box.scrollTop = 0; const b = r(box); swipe = {id: box.id, x: b.left + b.width / 2, y: b.top + b.height * 0.75, dy: -b.height * 0.5, more: box.scrollHeight - box.clientHeight}; }
  const last = all[all.length - 1];
  return JSON.stringify({tab: panel.dataset.tab, layout: hud.dataset.layout, controls: all.length, last: last.id || last.textContent.trim(), bad, swipe,
    font: parseFloat(getComputedStyle(last).fontSize), lastHeight: Math.round(r(last).height), width: innerWidth, height: innerHeight,
    tabs: [...document.querySelectorAll('#hud-tabs [role=tab]')].filter((b) => !b.hidden).map((b) => b.dataset.tab)});
})(%s)`

// framesJS waits until the page has placed its parts (queueLayout of web/app.js does it in the next frame).
const framesJS = `new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() => r('ok'))))`

// scrollKeptJS scrolls a box to its end and lets the page place its parts again. The box must stay there. Then a warning
// comes up in the bar, which must be seen.
const scrollKeptJS = `(async () => { const e = document.getElementById(%q); e.scrollTop = 1e6; const was = e.scrollTop;
  const again = () => { window.dispatchEvent(new Event('resize')); return ` + framesJS + `; };
  await again();
  if (Math.abs(e.scrollTop - was) > 1) return was + ' px, then ' + e.scrollTop;
  for (const id of ['tm-warning', 'st-scene']) {
    const w = document.getElementById(id), text = w.textContent;
    if (!w.hidden) return id + ' is there already';
    e.scrollTop = 1e6;
    w.textContent = text || 'Locked';
    w.hidden = false;
    await ` + framesJS + `; // (the page need not place its parts for it: the bar may stay as high as it was)
    const b = w.getBoundingClientRect(), hit = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
    w.hidden = true;
    w.textContent = text;
    await again();
    if (b.height === 0 || hit !== w) return id + ' came up out of sight at ' + Math.round(b.top) + '-' + Math.round(b.bottom);
  }
  if (e.id !== 'hud') return 'kept';
  // The bar with every row it can have: the panel must still be usable, from its tabs to its last control
  const w = document.getElementById('tm-warning'), clip = document.getElementById('clip-bar'), sc = document.getElementById('sc-bar'), mine = document.createElement('button');
  mine.textContent = 'Button';
  sc.append(mine);
  w.hidden = clip.hidden = sc.hidden = false;
  await again();
  const panel = document.querySelector('#hud-details .tab:not([hidden])'), bad = [];
  const list = [...document.querySelectorAll('#hud-tabs button:not([hidden])'), ...panel.querySelectorAll('button, select, input, a')].filter((c) => c.getClientRects().length > 0);
  for (const from of [0, 1e6]) for (const c of list) {
    e.scrollTop = from;
    c.scrollIntoView({block: 'nearest'}); // as the browser does for what gets the focus
    const b = c.getBoundingClientRect(), hit = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
    if (!hit || !(c === hit || c.contains(hit) || hit.contains(c) && hit.tagName === 'LABEL')) bad.push((c.id || c.textContent) + ' at ' + Math.round(b.top) + '-' + Math.round(b.bottom) + ' under ' + (hit && (hit.id || hit.className || hit.tagName)) + ', scrolled ' + Math.round(e.scrollTop) + ' of ' + (e.scrollHeight - e.clientHeight));
    const n = w.getBoundingClientRect();
    if (from && [n.top + 4, n.bottom - 4].some((y) => document.elementFromPoint(n.left + n.width / 2, y) !== w)) bad.push('the warning at ' + Math.round(n.top) + '-' + Math.round(n.bottom));
  }
  const low = document.getElementById('hud-bar').getBoundingClientRect().bottom, all = e.getBoundingClientRect();
  if (all.bottom - low < 100) bad.push('only ' + Math.round(all.bottom - low) + ' px are left for the panel');
  mine.remove();
  w.hidden = clip.hidden = sc.hidden = true;
  await again();
  return bad.length ? 'with a high bar, out of reach: ' + bad.slice(0, 4).join(', ') : 'kept'; })()`

// scrollOthersJS does the like with the Settings tab, open already, while the device's keyboard is open and, on a screen
// held upright, with the own keyboard below. Another tab must then start at its top.
const scrollOthersJS = `(async () => { const e = document.getElementById('hud-details'), sink = document.getElementById('sink'), bad = [];
  const again = () => { window.dispatchEvent(new Event('resize')); return ` + framesJS + `; };
  const look = async (what, layout) => {
    await again();
    if (document.getElementById('hud').dataset.layout !== layout) { bad.push(what + ': the layout is ' + document.getElementById('hud').dataset.layout); return; }
    e.scrollTop = 1e6;
    const was = e.scrollTop;
    if (was < 10) { bad.push(what + ': nothing to scroll'); return; }
    await again();
    if (Math.abs(e.scrollTop - was) > 1) bad.push(what + ': ' + was + ' px, then ' + e.scrollTop);
    document.getElementById('gest-open').click();
    await again();
    if (e.scrollTop !== 0) bad.push(what + ': another tab starts at ' + e.scrollTop);
    document.getElementById('gest-back').click();
    await again();
  };
  // With the panel closed and everything in the bar, the bar scrolls by itself: the warnings must stay in sight, and the
  // last button must be reachable
  const hud = document.getElementById('hud'), more = document.getElementById('hud-more'), sc = document.getElementById('sc-bar'), clip = document.getElementById('clip-bar');
  const notes = async (what, layout, ids = ['tm-warning', 'st-scene']) => {
    const mine = [...Array(8)].map((_, i) => { const b = document.createElement('button'); b.textContent = 'Button ' + i; return b; });
    more.click();
    sc.append(...mine);
    sc.hidden = clip.hidden = false;
    await again();
    hud.scrollTop = 1e6;
    if (hud.dataset.layout !== layout || hud.scrollTop < 10) bad.push(what + ': the bar scrolls ' + hud.scrollTop + ' px in the layout ' + hud.dataset.layout);
    for (const id of ids) {
      const w = document.getElementById(id), text = w.textContent;
      w.textContent = text || 'Locked';
      w.hidden = false;
      await ` + framesJS + `;
      for (const top of [0, 1e6]) {
        hud.scrollTop = top;
        const b = w.getBoundingClientRect();
        if (b.height === 0 || [b.top + 4, b.bottom - 4].some((y) => document.elementFromPoint(b.left + b.width / 2, y) !== w)) bad.push(what + ': ' + id + ' came up out of sight at ' + Math.round(b.top) + '-' + Math.round(b.bottom) + ' in ' + hud.clientHeight + ' px, scrolled ' + Math.round(hud.scrollTop));
      }
      const last = layout === 'side' ? mine[7] : mine[0], l = last.getBoundingClientRect();
      if (document.elementFromPoint(l.left + l.width / 2, l.top + l.height / 2) !== last) bad.push(what + ': with ' + id + ' the last button is out of reach at ' + Math.round(l.top) + '-' + Math.round(l.bottom));
      w.hidden = true;
      w.textContent = text;
    }
    mine.forEach((b) => b.remove());
    sc.hidden = clip.hidden = true;
    more.click();
    await again();
  };
  if (hud.dataset.layout === 'side') await notes('beside the video', 'side');
  sink.focus();
  window.__y2SelftestKeyboard(Math.round(innerHeight * 0.45));
  await look('keyboard', 'kbd');
  if (innerWidth > innerHeight) {
    await notes('keyboard', 'kbd');
    for (const part of [0.55, 0.6]) { // the status line gives way to the warning
      window.__y2SelftestKeyboard(Math.round(innerHeight * part));
      await again();
      await notes('keyboard of ' + part, 'kbd', ['tm-warning']);
    }
  }
  window.__y2SelftestKeyboard(0);
  sink.blur();
  await again();
  if (innerHeight > innerWidth) {
    document.getElementById('nb-on').click();
    await look('own keyboard', 'notebook');
    document.getElementById('nb-on').click();
    await again();
  }
  return bad.join('; '); })()`

type reached struct {
	Tab      string   `json:"tab"`
	Tabs     []string `json:"tabs"`
	Layout   string   `json:"layout"`
	Controls int      `json:"controls"`
	Last     string   `json:"last"`
	Bad      []string `json:"bad"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
	Swipe    *struct {
		ID   string  `json:"id"`
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
		DY   float64 `json:"dy"`
		More float64 `json:"more"`
	} `json:"swipe"`
}

// textProbeJS is the width of a text set in the size of the panel: it shows that enlarging the text has an effect.
const textProbeJS = `(() => { const e = document.getElementById('tab-btn-settings'), g = document.createRange(); g.selectNodeContents(e);
  return String(g.getBoundingClientRect().width); })()`

// runReach checks on each of reachScreens, in English and in Japanese, that every control of every tab can be used, down
// to the last one: hudfit.go checks that the tabs need no scrolling on the common screens, this one that nothing is out
// of reach on the others. All screens are gone through before it fails, so that one run shows everything.
func runReach(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- every control of the panel is within reach")
	if hudShots != "" {
		if err := os.MkdirAll(hudShots, 0o700); err != nil {
			return err
		}
	}
	if _, err := cdp.call(ctx, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}); err != nil {
		return err
	}
	only, err := regexp.Compile(reachOnly)
	if err != nil {
		return err
	}
	var failed []string
	n := 0
	for _, s := range reachScreens {
		if !only.MatchString(s.name) {
			continue
		}
		n++
		insets := map[string]any{"top": s.top, "right": s.right, "bottom": s.bottom, "left": s.left}
		if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": s.w, "height": s.h, "deviceScaleFactor": 2, "mobile": true}); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": insets}); err != nil {
			return err
		}
		sa, err := json.Marshal(insets)
		if err != nil {
			return err
		}
		for _, lang := range []string{"en", "ja"} {
			if err := setHudLang(ctx, cdp, lang); err != nil {
				return err
			}
			time.Sleep(400 * time.Millisecond) // the page places its parts again
			if err := setTextSize(ctx, cdp, s); err != nil {
				return err
			}
			// The button for the terminal is hidden here (the gateway runs without -shell), but must fit in as well
			if _, err := evaluate(ctx, cdp, `(() => { document.getElementById('term-open').hidden = false; return 'ok'; })()`); err != nil {
				return err
			}
			moved, err := evaluate(ctx, cdp, steadyJS)
			if err != nil {
				return err
			}
			if moved != "" {
				failed = append(failed, fmt.Sprintf("%s (%s): the buttons move with the frame rate: %s", s.name, lang, moved))
			}
			swiped := 0
			tabs := []string{"status"}
			for i := 0; i < len(tabs); i++ {
				if err := openReachTab(ctx, cdp, tabs[i]); err != nil {
					failed = append(failed, fmt.Sprintf("%s (%s), tab %s: %v", s.name, lang, tabs[i], err))
					continue
				}
				time.Sleep(250 * time.Millisecond)
				v, err := evaluate(ctx, cdp, fmt.Sprintf(reachJS, sa))
				if err != nil {
					return err
				}
				var f reached
				if err := json.Unmarshal([]byte(v), &f); err != nil {
					return fmt.Errorf("cannot go through the controls: %s", v)
				}
				if f.Width != s.w || f.Height != s.h {
					return fmt.Errorf("[reach] %s: the page is %dx%d, want %dx%d", s.name, f.Width, f.Height, s.w, s.h)
				}
				if i == 0 {
					tabs = append(f.Tabs, "gestures", "buttons")
				}
				if f.Swipe != nil {
					// It must also scroll under a finger, not only from the script
					swiped++
					if err := gesture(ctx, cdp, [][2]float64{{f.Swipe.X, f.Swipe.Y}}, 0, f.Swipe.DY, 1, 12); err != nil {
						return err
					}
					time.Sleep(200 * time.Millisecond)
					top, err := evaluate(ctx, cdp, fmt.Sprintf(`String(document.getElementById(%q).scrollTop > 0)`, f.Swipe.ID))
					if err != nil {
						return err
					}
					if top != "true" {
						f.Bad = append(f.Bad, fmt.Sprintf("#%s has %.0f px more below but does not scroll under a finger", f.Swipe.ID, f.Swipe.More))
					}
					kept, err := evaluateAwait(ctx, cdp, fmt.Sprintf(scrollKeptJS, f.Swipe.ID))
					if err != nil {
						return err
					}
					if kept != "kept" {
						f.Bad = append(f.Bad, fmt.Sprintf("#%s scrolled, then the page placed its parts: %s", f.Swipe.ID, kept))
					}
				}
				if hudShots != "" {
					if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("reach-%s-%s-%s.png", s.name, lang, tabs[i]))); err != nil {
						return err
					}
				}
				if strings.HasPrefix(s.name, "iphone-small-landscape") && f.Layout != "overlay" { // or nothing checks a panel over the video
					f.Bad = append(f.Bad, "the layout is "+f.Layout)
				}
				if f.Tab != tabs[i] || f.Controls == 0 {
					f.Bad = append(f.Bad, fmt.Sprintf("the tab shown is %s with %d controls", f.Tab, f.Controls))
				}
				for _, b := range f.Bad {
					failed = append(failed, fmt.Sprintf("%s (%s, %s), tab %s: %s", s.name, lang, f.Layout, tabs[i], b))
				}
				drainLines(ctx, lines, time.Millisecond)
			}
			if lang == "en" && (s.name == "iphone-portrait" || s.name == "iphone-landscape") {
				if err := openReachTab(ctx, cdp, "settings"); err != nil {
					return err
				}
				bad, err := evaluateAwait(ctx, cdp, scrollOthersJS)
				if err != nil {
					return err
				}
				if bad != "" {
					failed = append(failed, fmt.Sprintf("%s: the Settings tab scrolled, then the page placed its parts: %s", s.name, bad))
				}
				drainLines(ctx, lines, time.Millisecond)
			}
			if len(tabs) < 5 {
				failed = append(failed, fmt.Sprintf("%s (%s): only the tabs %v", s.name, lang, tabs))
			}
			fmt.Printf("  %s %dx%d %s: went through %s (%d of them scroll)\n", s.name, s.w, s.h, lang, strings.Join(tabs, ", "), swiped)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("[reach] %d out of reach:\n    %s", len(failed), strings.Join(failed, "\n    "))
	}
	if n == 0 {
		return fmt.Errorf("[reach] no screen matches %q", reachOnly)
	}
	fmt.Printf("  ✔ [reach] on %d screens, in English and Japanese, every control of every tab can be used\n", n)
	return nil
}

// openReachTab opens the panel and shows tab t by tapping, after scrolling to what it taps where a finger can scroll.
func openReachTab(ctx context.Context, cdp *client, t string) error {
	tap := func(id string) error {
		// On a busy machine a tab just opened may not have its place yet, and would move under the finger
		if _, err := evaluateAwait(ctx, cdp, framesJS); err != nil {
			return err
		}
		if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const e = document.getElementById(%q);
		  for (let p = e.parentElement; p && p !== document.documentElement; p = p.parentElement) {
		    if (!/^(auto|scroll)$/.test(getComputedStyle(p).overflowY)) continue;
		    const b = e.getBoundingClientRect(), q = p.getBoundingClientRect(), bar = document.getElementById('hud-bar');
		    const top = p.id === 'hud' && !bar.contains(e) ? bar.getBoundingClientRect().bottom : q.top; // the bar stays at the top
		    p.scrollTop += b.bottom > q.bottom ? b.bottom - q.bottom + 4 : b.top < top ? b.top - top - 4 : 0;
		  } return 'ok'; })()`, id)); err != nil {
			return err
		}
		if err := tapElement(ctx, cdp, id); err != nil {
			return err
		}
		time.Sleep(100 * time.Millisecond)
		return nil
	}
	if closed, err := evaluate(ctx, cdp, `String(document.getElementById('hud-details').hidden)`); err != nil {
		return err
	} else if closed == "true" {
		if err := tap("hud-more"); err != nil {
			return err
		}
	}
	btn := "tab-btn-" + t
	if inSettings := map[string]string{"gestures": "gest-open", "buttons": "sc-open"}[t]; inSettings != "" {
		if err := tap("tab-btn-settings"); err != nil {
			return err
		}
		btn = inSettings
	}
	if err := tap(btn); err != nil {
		return err
	}
	got, err := evaluate(ctx, cdp, `(() => { const p = [...document.querySelectorAll('#hud-details .tab')].find((e) => !e.hidden);
	  return document.getElementById('hud-details').hidden ? 'closed' : (p ? p.dataset.tab : 'none'); })()`)
	if err == nil && got != t {
		err = fmt.Errorf("tapping %s shows %q", btn, got)
	}
	return err
}

// setTextSize enlarges the text of the page only, as a browser's setting for the text size does.
func setTextSize(ctx context.Context, cdp *client, s reachScreen) error {
	set := func(v string) (float64, error) {
		if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(document.documentElement.style.setProperty('-webkit-text-size-adjust', %q), window.dispatchEvent(new Event('resize')), 'ok')`, v)); err != nil {
			return 0, err
		}
		time.Sleep(300 * time.Millisecond)
		w, err := evaluate(ctx, cdp, textProbeJS)
		if err != nil {
			return 0, err
		}
		var f float64
		_, err = fmt.Sscan(w, &f)
		return f, err
	}
	if err := openReachTab(ctx, cdp, "status"); err != nil {
		return err
	}
	before, err := set("100%")
	if err != nil || s.text == 0 {
		return err
	}
	after, err := set(fmt.Sprintf("%d%%", s.text))
	if err != nil {
		return err
	}
	if after < before*1.1 {
		return fmt.Errorf("[reach] %s: the text did not get larger (%.1f px wide, then %.1f)", s.name, before, after)
	}
	return nil
}
