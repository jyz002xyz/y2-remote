package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// What the page says while the browser asks whether it may read the clipboard, and after a refusal (part of -clipboard).
//
// Headless Chrome has no "Paste" bubble, so navigator.clipboard.read is replaced on the page by one that answers when
// the check says so, and the page is told it runs in WebKit, Firefox or Chromium by hiding or keeping userAgentData.
// The mouse presses are real input events: WebKit stops the page inside read(), so the hint must be on the screen
// between the press and the click.

const clipAskSetup = `(() => {
  const s = window.__y2Ask = { perm: 'prompt', reads: [], calls: 0, hintAtRead: false, hints: 0 };
  const hint = document.getElementById('clip-hint');
  new MutationObserver(() => { if (!hint.hidden) s.hints++; }).observe(hint, { attributes: true, attributeFilter: ['hidden'] });
  const set = (o, k, value) => Object.defineProperty(o, k, { value, configurable: true });
  const realRead = navigator.clipboard.read;
  set(navigator.clipboard, 'read', () => { s.calls++; s.hintAtRead = !hint.hidden;
    if (s.allow) return realRead.call(navigator.clipboard);
    return new Promise((ok, no) => s.reads.push({ ok, no })); });
  set(navigator.permissions, 'query', async () => ({ state: s.perm }));
  s.family = (f) => { delete navigator.userAgentData; delete navigator.userAgent;
    if (f !== 'chromium') set(navigator, 'userAgentData', undefined);
    if (f === 'firefox') set(navigator, 'userAgent', 'Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0'); return f; };
  s.refuse = () => { s.reads.pop().no(new DOMException('refused', 'NotAllowedError')); return 'ok'; };
  s.give = (t) => { s.reads.pop().ok([{ types: ['text/plain'], getType: async () => new Blob([t], { type: 'text/plain' }) }]); return 'ok'; };
  s.end = () => { delete navigator.clipboard.read; delete navigator.permissions.query; s.family('chromium'); return 'ok'; };
  return 'ok'; })()`

// clipAskJS tells what is shown and where. problem: outside the visible area (vh: its height), under the bubble that
// the browser draws around the pressed point, over the HUD, the key row or a notice, or cut off.
const clipAskJS = `((id, x, y, vh) => {
  const el = document.getElementById(id);
  if (el.hidden) return JSON.stringify({ text: '', problem: '' });
  const box = (e) => e.getBoundingClientRect();
  const b = box(el), p = [], C = Y2Clipboard;
  const over = (l, t, r, bt) => l < b.right - 1 && b.left + 1 < r && t < b.bottom - 1 && b.top + 1 < bt;
  if (b.left < 0 || b.top < 0 || b.right > innerWidth + 1 || b.bottom > vh + 1) p.push('outside the visible area');
  if (el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1) p.push('cut off');
  if (id === 'clip-hint' && over(x - C.BUBBLE_X, y - C.BUBBLE_Y, x + C.BUBBLE_X, y + C.BUBBLE_Y)) p.push('under the bubble');
  for (const o of ['clip-ask', 'hud', 'hud-details', 'keyrow', 'nb', 'toast']) {
    const e = document.getElementById(o);
    if (o === id || !e || e.hidden || !e.getClientRects().length) continue;
    const r = box(e);
    if (over(r.left, r.top, r.right, r.bottom)) p.push('over #' + o);
  }
  const m = id === 'clip-ask' ? document.getElementById('clip-ask-retry') : null;
  if (m) { const r = box(m); if (document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2) !== m) p.push('"Try again" cannot be pressed'); }
  return JSON.stringify({ text: (id === 'clip-ask' ? document.getElementById('clip-ask-text') : el).textContent, problem: p.join(', '),
    at: Math.round(b.left) + ',' + Math.round(b.top) + ' ' + Math.round(b.width) + 'x' + Math.round(b.height) });
})(%q, %f, %f, %f)`

type clipAsk struct {
	ctx  context.Context
	cdp  *client
	lang string
	x, y float64 // where the last button was pressed
	kbd  float64 // height of the (pretended) software keyboard
	h    float64
}

func (a *clipAsk) js(expr string) error {
	_, err := evaluate(a.ctx, a.cdp, expr)
	return err
}

func (a *clipAsk) mouse(typ string) error {
	_, err := a.cdp.call(a.ctx, "Input.dispatchMouseEvent", map[string]any{"type": typ, "x": a.x, "y": a.y, "button": "left", "clickCount": 1,
		"buttons": map[string]int{"mousePressed": 1}[typ]})
	return err
}

// down presses the mouse button on an element; mouse("mouseReleased") makes it a click. It waits until the element stays
// where it is and can be pressed there: after the window changed its size, the page is laid out again a little later.
func (a *clipAsk) down(id string) error {
	var p struct{ X, Y float64 }
	last := ""
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		v, err := evaluate(a.ctx, a.cdp, fmt.Sprintf(`(() => { const e = document.getElementById(%q);
		  if (!e.getClientRects().length) document.getElementById('clip-open').click();
		  e.scrollIntoView({block: 'nearest'}); const r = e.getBoundingClientRect(), x = r.left + r.width / 2, y = r.top + r.height / 2;
		  return e.contains(document.elementFromPoint(x, y)) ? JSON.stringify({X: x, Y: y, w: innerWidth, h: innerHeight}) : 'covered at ' + x + ',' + y; })()`, id))
		if err != nil {
			return err
		}
		if v == last && json.Unmarshal([]byte(v), &p) == nil {
			break
		}
		last = v
		if time.Now().After(end) {
			return fmt.Errorf("[clipboard ask] #%s cannot be pressed (%s)", id, v)
		}
	}
	a.x, a.y = p.X, p.Y
	return a.mouse("mousePressed")
}

// see waits until #id shows the text of key ("" : hidden) and checks its place.
func (a *clipAsk) see(name, id, key string) error {
	want := ""
	if key != "" {
		var err error
		if want, err = uiFormat(a.lang, key, map[string]string{"key": "Ctrl+V"}); err != nil {
			return err
		}
	}
	var r struct{ Text, Problem, At string }
	var v string
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		var err error
		if v, err = evaluate(a.ctx, a.cdp, fmt.Sprintf(clipAskJS, id, a.x, a.y, a.h-a.kbd)); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return fmt.Errorf("[clipboard ask] %s: %q: %w", name, v, err)
		}
		if r.Text == want {
			break
		}
		if time.Now().After(end) {
			return fmt.Errorf("[clipboard ask] %s: #%s shows %q, want %q", name, id, r.Text, want)
		}
	}
	// On a phone held sideways the open panel leaves no room for the message with its buttons: it lies over the panel,
	// on top, until it is closed. The hint stays clear of the panel there, but may lie over that message (after "Try
	// again") or over a notice. Both must still be inside the visible area, whole, and "Try again" must take a press
	if a.h < 400 {
		allowed := map[string][]string{"clip-ask": {"over #hud", "over #hud-details", "over #toast"}, "clip-hint": {"over #clip-ask", "over #toast"}}[id]
		r.Problem = strings.Join(slices.DeleteFunc(strings.Split(r.Problem, ", "), func(p string) bool { return slices.Contains(allowed, p) }), ", ")
	}
	if r.Problem != "" {
		return fmt.Errorf("[clipboard ask] %s: %s (pressed at %.0f,%.0f): %s", name, r.At, a.x, a.y, r.Problem)
	}
	fmt.Printf("  ✔ [clipboard ask] %s: %q %s\n", name, want, r.At)
	return nil
}

const (
	askPaste   = `Press "Paste" in the bubble`
	askMenu    = `Press "Paste" in the small menu next to the button`
	askAllow   = `Choose "Allow" in the browser's question about the clipboard`
	askRefused = `The clipboard could not be read. Try again, then press "Paste"`
	askAgain   = `The clipboard could not be read again. Another way: click the remote screen and press {key}`
	askTouch   = `The clipboard could not be read again. Another way: touch and hold the box below, and choose "Paste"`
	askBlocked = `The browser blocks reading the clipboard on this site. Allow "Clipboard" in the site settings (the icon at the left of the address), then try again`
)

// checkClipAsk: waiting, read, refused, tried again and blocked, at desktop and phone sizes, in lang and other. The
// caller has turned on the toast recorder; the page must be connected.
func checkClipAsk(ctx context.Context, cdp *client, lines <-chan string, lang, other string) error {
	a := &clipAsk{ctx: ctx, cdp: cdp, lang: lang}
	if err := a.js(clipAskSetup); err != nil {
		return err
	}
	defer func() {
		_, _ = evaluate(ctx, cdp, `window.__y2SelftestKeyboard(0, 0)`)
		_, _ = evaluate(ctx, cdp, `window.__y2Ask.end()`)
		_, _ = cdp.call(ctx, "Emulation.clearDeviceMetricsOverride", map[string]any{})
		_ = setLangSelect(ctx, cdp, "auto")
	}()
	steps := func(fs ...func() error) error {
		for _, f := range fs {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}
	js := func(expr string) func() error { return func() error { return a.js(expr) } }
	down := func(id string) func() error { return func() error { return a.down(id) } }
	up := func() error { return a.mouse("mouseReleased") }
	see := func(name, id, key string) func() error { return func() error { return a.see(name, id, key) } }
	want := func(name, expr, v string) func() error {
		return func() error {
			if got, err := waitJS(ctx, cdp, expr, v, 3*time.Second); err != nil {
				return fmt.Errorf("[clipboard ask] %s: %s = %q, want %q", name, expr, got, v)
			}
			fmt.Printf("  ✔ [clipboard ask] %s\n", name)
			return nil
		}
	}

	for _, s := range []struct {
		w, h   int
		mobile bool
		kbd    int
		lang   string
	}{{1280, 800, false, 0, lang}, {390, 664, true, 0, lang}, {390, 664, true, 0, other}, {390, 844, true, 336, other}, {667, 375, true, 0, other}} {
		if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": s.w, "height": s.h, "deviceScaleFactor": 1, "mobile": s.mobile}); err != nil {
			return fmt.Errorf("Emulation.setDeviceMetricsOverride: %w", err)
		}
		if err := setLangSelect(ctx, cdp, s.lang); err != nil {
			return err
		}
		a.lang, a.h, a.kbd = s.lang, float64(s.h), float64(s.kbd)
		at := fmt.Sprintf("%dx%d (keyboard %d) %s: ", s.w, s.h, s.kbd, s.lang)
		if err := steps(
			js(fmt.Sprintf(`window.__y2SelftestKeyboard(%d, 0)`, s.kbd)),
			js(`(window.__y2Ask.family('webkit'), window.__y2Ask.perm = 'prompt')`),
			down("clip-send"), see(at+"Safari, the hint while the button is held", "clip-hint", askPaste),
			up, want(at+"the read starts in the click, with the hint already shown", `String(window.__y2Ask.reads.length === 1 && window.__y2Ask.hintAtRead)`, "true"),
			js(`window.__y2Ask.refuse()`), see(at+"the hint goes when refused", "clip-hint", ""),
			see(at+"refused", "clip-ask", askRefused),
			down("clip-ask-retry"), see(at+"trying again, the hint", "clip-hint", askPaste),
			up, want(at+"\"Try again\" reads in its click", `String(window.__y2Ask.reads.length === 1 && window.__y2Ask.hintAtRead)`, "true"),
			js(`(window.__y2Ask.perm = 'denied', window.__y2Ask.refuse())`), see(at+"blocked", "clip-ask", askBlocked),
			js(`window.__y2Ask.perm = 'prompt'`), down("clip-ask-retry"), up,
			want(at+"read once more", `String(window.__y2Ask.reads.length)`, "1"),
			js(`window.__y2Ask.refuse()`),
		); err != nil {
			return err
		}
		// Which other way is offered follows the pointer of the device
		again, box := askAgain, "0"
		if v, err := evaluate(ctx, cdp, `String(matchMedia('(pointer: coarse)').matches)`); err != nil {
			return err
		} else if v == "true" {
			again, box = askTouch, "1"
		}
		if err := steps(see(at+"refused again: another way", "clip-ask", again),
			want(at+"a box to paste into, only for touch", `String(document.getElementById('clip-ask-box').getClientRects().length)`, box),
			down("clip-ask-close"), up, see(at+"closed", "clip-ask", "")); err != nil {
			return err
		}
	}

	// The box: typing does nothing, and a paste is sent as the button would have sent it, without getting into the page
	touch := func(on bool) error {
		_, err := cdp.call(ctx, "Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "pointer", "value": map[bool]string{true: "coarse"}[on]}}})
		return err
	}
	if err := touch(true); err != nil {
		return fmt.Errorf("Emulation.setEmulatedMedia: %w", err)
	}
	if v, err := evaluate(ctx, cdp, `String(matchMedia('(pointer: coarse)').matches)`); err != nil {
		return err
	} else if v != "true" { // Chrome cannot pretend it: answer for the page
		if err := a.js(`(window.__y2Media = matchMedia, window.matchMedia = (q) => q === '(pointer: coarse)' ? { matches: true } : window.__y2Media.call(window, q), 'ok')`); err != nil {
			return err
		}
		defer func() { _, _ = evaluate(ctx, cdp, `(window.matchMedia = window.__y2Media, 'ok')`) }()
	}
	refuse := js(`window.__y2Ask.refuse()`)
	if err := steps(down("clip-send"), up, want("one read (box)", `String(window.__y2Ask.reads.length)`, "1"), refuse, see("refused (box)", "clip-ask", askRefused),
		down("clip-ask-retry"), up, want("one more read (box)", `String(window.__y2Ask.reads.length)`, "1"), refuse, see("the box", "clip-ask", askTouch),
		down("clip-ask-box"), up, want("the box has the focus", `document.activeElement.id`, "clip-ask-box"),
		func() error {
			_, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "typed"})
			return err
		},
		want("typing does nothing", `document.getElementById('clip-ask-box').textContent`, ""),
		js(fmt.Sprintf(`(() => { const d = new DataTransfer(); d.setData('text/plain', %q); d.setData('text/html', '<b>x</b>');
			document.getElementById('clip-ask-box').dispatchEvent(new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true })); return 'ok'; })()`, clipText+" box"))); err != nil {
		return err
	}
	if err := expectWithout(ctx, lines, []check{
		{"[clipboard ask] the box: the text was sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard ask] the box: the host announced it back", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}, regexp.MustCompile(`^SELFTEST clip paste key sent`), "[clipboard ask] the box must not press the paste key of \"Send clipboard to host\""); err != nil {
		return err
	}
	if err := steps(see("closed after the paste", "clip-ask", ""), want("nothing got into the page", `document.getElementById('clip-ask-box').innerHTML`, "")); err != nil {
		return err
	}
	if err := touch(false); err != nil {
		return err
	}

	// Reading after "Try again" sends, once, what the first button would have sent (from here on in a large window)
	if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false}); err != nil {
		return fmt.Errorf("Emulation.setDeviceMetricsOverride: %w", err)
	}
	a.h, a.kbd = 800, 0
	if err := steps(js(`window.__y2Ask.family('webkit')`), down("clip-send"), up,
		want("one read", `String(window.__y2Ask.reads.length)`, "1"),
		js(`window.__y2Ask.refuse()`), see("refused", "clip-ask", askRefused), down("clip-ask-retry"), up,
		want("one read after \"Try again\"", `String(window.__y2Ask.reads.length)`, "1"),
		js(fmt.Sprintf(`window.__y2Ask.give(%q)`, clipText+" ask"))); err != nil {
		return err
	}
	if err := expectWithout(ctx, lines, []check{
		{"[clipboard ask] \"Try again\": the text was sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard ask] \"Try again\": the host announced it back", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}, regexp.MustCompile(`^SELFTEST clip paste key sent`), "[clipboard ask] \"Send clipboard to host\" must not press the paste key"); err != nil {
		return err
	}
	if err := steps(see("nothing stays after a successful read (hint)", "clip-hint", ""), see("nothing stays after a successful read (message)", "clip-ask", ""),
		// A press that does not become a click
		down("clip-send"), see("held", "clip-hint", askPaste), func() error { a.x, a.y = 5, 5; return a.mouse("mouseMoved") }, up,
		see("moved away: the hint goes", "clip-hint", ""), want("nothing was read", `String(window.__y2Ask.reads.length)`, "0"),
		// Browsers that keep the page running: only when the answer takes longer
		js(`window.__y2Ask.family('firefox')`), down("clip-send"), see("Firefox, held: no hint yet", "clip-hint", ""), up,
		see("Firefox, waiting", "clip-hint", askMenu), js(`window.__y2Ask.refuse()`), see("Firefox, refused", "clip-ask", askRefused+" in the small menu"),
		js(`(window.__y2Ask.family('chromium'))`), down("clip-send"), up,
		see("Chrome, waiting for the answer", "clip-hint", askAllow), js(`window.__y2Ask.refuse()`), see("Chrome: the hint goes", "clip-hint", ""),
		down("clip-ask-close"), up,
		// Allowed for good: nothing flickers, also when the read is slow
		js(`(window.__y2Ask.perm = 'granted', window.__y2Ask.hints = 0)`), down("clip-send"), up,
		want("allowed: one read", `String(window.__y2Ask.reads.length)`, "1"),
		func() error { time.Sleep(600 * time.Millisecond); return nil },
		want("allowed: no hint, also with a slow read", `String(window.__y2Ask.hints)`, "0"),
		js(`(window.__y2Ask.allow = true, window.__y2Ask.refuse())`),
		down("clip-send"), up,
	); err != nil {
		return err
	}
	// The real read of Chrome, with the permission this check gave
	if err := expect(ctx, lines, []check{
		{"[clipboard ask] allowed: Chrome's own read was sent", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard ask] allowed: the host announced it back", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}); err != nil {
		return err
	}
	return want("allowed: no hint with Chrome's own read", `String(window.__y2Ask.hints)`, "0")()
}
