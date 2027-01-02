package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var terminalAllow string // -terminal: the command that allows terminals to the passkey

// terminalPage drives the terminal of the page (web/terminal.js).
type terminalPage struct {
	ctx   context.Context
	cdp   *client
	lines <-chan string
}

// wait waits until the expression is true in the page.
func (p terminalPage) wait(name, expr string) error {
	last := ""
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		v, err := evaluate(p.ctx, p.cdp, `(() => { try { return String(!!(`+expr+`)); } catch (e) { return String(e); } })()`) // (not there yet)
		if err != nil {
			return fmt.Errorf("[terminal] %s: %w", name, err)
		}
		if last = v; v == "true" {
			fmt.Println("  ✔ [terminal] " + name)
			return nil
		}
		drainLines(p.ctx, p.lines, time.Millisecond)
	}
	text, _ := evaluate(p.ctx, p.cdp, `(document.getElementById('term') || document.body).innerText.slice(0, 1500)`)
	return fmt.Errorf("[terminal] not in time: %s (%s). The page shows:\n%s", name, last, text)
}

// row is an expression: whether a line of the terminal matches the regular expression.
func row(re string) string {
	return `[...document.querySelectorAll('#term .xterm-rows > div')].some((r) => /` + re + `/.test(r.textContent))`
}

func (p terminalPage) click(expr string) error {
	_, err := p.cdp.call(p.ctx, "Runtime.evaluate", map[string]any{"expression": expr + `.click()`, "userGesture": true})
	return err
}

// keys types with a physical keyboard; \r is Enter.
func (p terminalPage) keys(s string) error {
	for _, c := range s {
		k := map[string]any{"type": "keyDown", "text": string(c), "key": string(c)}
		if c == '\r' {
			k["key"], k["code"], k["windowsVirtualKeyCode"] = "Enter", "Enter", 13
		}
		if _, err := p.cdp.call(p.ctx, "Input.dispatchKeyEvent", k); err != nil {
			return err
		}
		k["type"] = "keyUp"
		delete(k, "text")
		if _, err := p.cdp.call(p.ctx, "Input.dispatchKeyEvent", k); err != nil {
			return err
		}
	}
	return nil
}

// tap taps the middle of what the expression gives, with a finger.
func (p terminalPage) tap(expr string) error {
	v, err := evaluate(p.ctx, p.cdp, `(() => { const e = `+expr+`; if (!e) return ''; const r = e.getBoundingClientRect(); return JSON.stringify([r.left + r.width / 2, r.top + r.height / 2]); })()`)
	if err != nil {
		return err
	}
	var at [2]float64
	if json.Unmarshal([]byte(v), &at) != nil {
		return fmt.Errorf("[terminal] not there: %s", expr)
	}
	if err := quickTap(p.ctx, p.cdp, at[0], at[1]); err != nil {
		return err
	}
	drainLines(p.ctx, p.lines, 20*time.Millisecond)
	return nil
}

// pad taps keys of the terminal's own keyboard, by their labels.
func (p terminalPage) pad(labels ...string) error {
	for _, l := range labels {
		b, _ := json.Marshal(l)
		if err := p.tap(`[...document.querySelectorAll('#term .kbd button')].find((b) => b._key.label === ` + string(b) + ` || b._key.code === ` + string(b) + `)`); err != nil {
			return err
		}
	}
	return nil
}

// pageFit zooms the whole page and back: "Reset page size" is above the terminal and takes a tap (it is not made), and
// its second line is there or not (note).
func (p terminalPage) pageFit(name, note string) error {
	if err := p.zoom(2); err != nil {
		return err
	}
	err := p.wait(name, `(() => { const b = document.getElementById('page-fit'), r = b.getBoundingClientRect(), n = document.getElementById('page-fit-note');
	  const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
	  return visualViewport.scale > 1.9 && r.width > 0 && !!top && b.contains(top) && !n.hidden === `+note+` && n.scrollWidth <= b.clientWidth; })()`)
	if err != nil {
		return err
	}
	if err := p.shot("page-fit-" + note); err != nil {
		return err
	}
	// Typed in the zoomed page, nothing reaches the shell: with this in front, the next command would fail
	if err := p.keys("zz"); err != nil {
		return err
	}
	press := p.pressOnce
	if note == "true" {
		press = p.pressTwice
	}
	if err := press(); err != nil {
		return err
	}
	if err := p.zoom(1); err != nil {
		return err
	}
	return p.wait("back at the usual size, the button is gone", `document.getElementById('page-fit').hidden`)
}

// zoom zooms the whole page.
func (p terminalPage) zoom(f float64) error {
	_, err := p.cdp.call(p.ctx, "Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": f})
	return err
}

// pressOnce presses "Reset page size" while nothing would end with the page: it opens anew at once (stopped here).
func (p terminalPage) pressOnce() error {
	v, err := evaluate(p.ctx, p.cdp, `(() => { let went = 0; const stay = (ev) => { went++; ev.preventDefault(); };
	  navigation.addEventListener('navigate', stay); document.getElementById('page-fit').click(); navigation.removeEventListener('navigate', stay);
	  return went + ' ' + document.getElementById('page-fit-sure').hidden; })()`)
	if err == nil && v != "1 true" {
		err = fmt.Errorf("[terminal] one press should open the page anew without asking: %s", v)
	}
	return err
}

// pressTwice presses "Reset page size" while a terminal would end with the page: the first press only asks, one right
// after it does nothing, and a later one opens the page anew (which is stopped here).
func (p terminalPage) pressTwice() error {
	press := `document.getElementById('page-fit').click(), `
	asks := `document.getElementById('page-fit-note').hidden && !document.getElementById('page-fit-sure').hidden && document.getElementById('page-fit-sure').scrollWidth <= document.getElementById('page-fit').clientWidth`
	if _, err := evaluate(p.ctx, p.cdp, `window.__went = 0, window.__stay = (ev) => { __went++; ev.preventDefault(); }, navigation.addEventListener('navigate', __stay), `+press+press+`'ok'`); err != nil {
		return err
	}
	if err := p.wait("pressed twice at once, it only asks", asks+` && __went === 0`); err != nil {
		return err
	}
	if err := p.shot("page-fit-sure"); err != nil {
		return err
	}
	if err := p.wait("not pressed again, it stops asking", `!document.getElementById('page-fit-note').hidden && document.getElementById('page-fit-sure').hidden`); err != nil {
		return err
	}
	if _, err := evaluate(p.ctx, p.cdp, press+`'ok'`); err != nil {
		return err
	}
	if err := p.wait("it asks again", asks); err != nil {
		return err
	}
	time.Sleep(1200 * time.Millisecond) // it counts from a second after the first press (web/app.js fitSure)
	if _, err := evaluate(p.ctx, p.cdp, press+`'ok'`); err != nil {
		return err
	}
	if err := p.wait("pressed again, the page opens anew", `__went === 1`); err != nil {
		return err
	}
	_, err := evaluate(p.ctx, p.cdp, `navigation.removeEventListener('navigate', __stay), 'ok'`)
	return err
}

func (p terminalPage) shot(name string) error {
	if hudShots == "" {
		return nil
	}
	if err := os.MkdirAll(hudShots, 0o700); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond)
	return saveShot(p.ctx, p.cdp, filepath.Join(hudShots, "terminal-"+name+".png"))
}

const (
	termCard  = `document.querySelector('#term .card')`
	termMain  = `document.querySelector('#term .card .main')`
	termReady = termMain + ` && !` + termMain + `.disabled`
	termOpen  = `document.getElementById('term') && document.querySelector('#term .sheet').hidden`
)

// runTerminal checks the terminal in the page, with a gateway that has terminals and the real service next to it
// (scripts/selftest-interrupt.sh terminal): the permission, the passkey, typing, the strict Content-Security-Policy,
// that nothing reaches the screen of the host meanwhile, and the keyboard and the fingers of a phone.
func runTerminal(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the terminal")
	p := terminalPage{ctx, cdp, lines}
	js := func(expr string) error { _, err := evaluate(ctx, cdp, expr); return err }
	steps := func(fs ...func() error) error {
		for _, f := range fs {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}
	if err := js(`window.__csp = []; document.addEventListener('securitypolicyviolation', (e) => __csp.push(e.effectiveDirective + ' ' + e.sourceFile + ':' + e.lineNumber)); 0`); err != nil {
		return err
	}
	loaded := `performance.getEntriesByType('resource').some((e) => /terminal|xterm|termkeys/.test(e.name))`
	err := steps(
		func() error { return p.wait("its button is there", `!document.getElementById('term-open').hidden`) },
		func() error { return p.wait("nothing of it is loaded before it is opened", `!`+loaded) },
		func() error { return p.click(`document.getElementById('term-open')`) },
		func() error {
			return p.wait("a passkey without permission is refused, with what to do", `/y2-remotectl shell allow/.test(`+termCard+`.innerText)`)
		},
		func() error { return p.shot("refused") },
		func() error {
			if out, err := exec.CommandContext(ctx, "sh", "-c", terminalAllow).CombinedOutput(); err != nil {
				return fmt.Errorf("%s: %w: %s", terminalAllow, err, out)
			}
			return nil
		},
		func() error { // the page is told once that there is no tmux
			return js(`(() => { const parse = JSON.parse; JSON.parse = (...a) => { const m = parse(...a); if (m && m.type === 'opened') { m.keeps = false; JSON.parse = parse; } return m; }; })(), 0`)
		},
		func() error { return p.zoom(2) },
		func() error {
			return p.wait("zoomed before it is open, the button does not say that it will end", `!document.getElementById('page-fit').hidden && document.getElementById('page-fit-note').hidden`)
		},
		func() error { return p.click(termMain) },
		func() error { return p.wait("allowed on the computer, the passkey opens it", termOpen) },
		func() error {
			return p.wait("once it is open, the button says so", `!document.getElementById('page-fit-note').hidden`)
		},
		func() error { return p.zoom(1) },
		func() error { return p.pageFit("without tmux, the button says that the terminal will end", "true") },
		func() error { return p.keys("echo a$((40+2))b\r") },
		func() error { return p.wait("typing", row(`a42b`)) },
		// The styles of xterm.js work although the page's policy forbids style elements and attributes
		func() error {
			return p.keys(`printf '\033[1;31mR\033[0m\033[38;2;1;2;3mT\033[0m%s\n' '` + "\u65e5\u672c" + `|'` + "\r")
		},
		func() error { return p.wait("colors and wide characters", row("^RT\u65e5\u672c\\|")) },
		func() error {
			return p.wait("16 colors and 24-bit colors are drawn", `(() => { const r = [...document.querySelectorAll('#term .xterm-rows > div')].find((d) => /^RT/.test(d.textContent));
			  const c = (t) => getComputedStyle([...r.querySelectorAll('span')].find((s) => s.textContent.startsWith(t))).color;
			  return c('T') === 'rgb(1, 2, 3)' && c('R') !== c('T') && c('R') !== getComputedStyle(document.querySelector('#term .xterm-rows')).color; })()`)
		},
		func() error {
			return p.wait("every character is as wide as its cells", `(() => { const r = [...document.querySelectorAll('#term .xterm-rows > div')].find((d) => /^RT/.test(d.textContent));
			  const w = document.querySelector('#term .xterm-screen').getBoundingClientRect().width; const n = document.createRange(); n.selectNodeContents(r);
			  const cols = window.__cols = Math.round(w / (r.querySelector('span').getBoundingClientRect().width)); return cols > 40 && r.getBoundingClientRect().width <= w + 1; })()`)
		},
		func() error { return p.wait("nothing was against the policy of the page", `__csp.length === 0`) },
		func() error { return p.shot("desktop") },
	)
	if err != nil {
		if v, e := evaluate(ctx, cdp, `(window.__csp || []).join('; ')`); e == nil && v != "" {
			err = fmt.Errorf("%w (policy: %s)", err, v)
		}
		return err
	}

	// Keys while nothing has the focus go neither to the host's screen nor are they lost for good
	sent, err := sentBy(ctx, lines, 300*time.Millisecond, func() error {
		if err := js(`document.activeElement.blur(), 0`); err != nil {
			return err
		}
		return p.keys("xecho fo''cus\r")
	})
	if err != nil {
		return err
	}
	if sent != "" {
		return fmt.Errorf("[terminal] keys reached the screen of the host: %s", sent)
	}
	if v, err := evaluate(ctx, cdp, `String([...document.body.children].filter((e) => !/SCRIPT|LINK/.test(e.tagName) && !/^(term|page-fit)$/.test(e.id)).every((e) => e.inert))`); err != nil || v != "true" {
		return fmt.Errorf("[terminal] the page behind it can be reached (%s, %v)", v, err)
	}

	// The connection goes and comes back: the terminal goes on in tmux, and the passkey is asked for again
	err = steps(
		func() error { return p.wait("a key brings the focus back, the ones after it are typed", row(`^focus`)) },
		func() error { return p.keys("X=kept\r") },
		func() error {
			return js(`(() => { const R = window.RTCPeerConnection; window.RTCPeerConnection = function (...a) {
			  const pc = window.__pc = new R(...a), make = pc.createDataChannel; window.__ch = {};
			  pc.createDataChannel = function (label, o) { return __ch[label] = make.call(this, label, o); };
			  return pc; }; })(), 0`)
		},
		func() error { return p.zoom(2) },
		func() error {
			return p.wait("zoomed again, the button says that it will end", `!document.getElementById('page-fit-note').hidden`)
		},
		func() error { return p.click(`document.getElementById('page-fit')`) }, // (it only asks)
		func() error { return p.click(`document.getElementById('reconnect')`) },
		func() error {
			return p.wait("an interruption is told", termCard+` && /interrupted/.test(`+termCard+`.innerText)`)
		},
		func() error {
			return p.wait("after it ended, the button neither says so nor asks any more", `!document.getElementById('page-fit').hidden && document.getElementById('page-fit-note').hidden && document.getElementById('page-fit-sure').hidden`)
		},
		p.pressOnce,
		func() error { return p.zoom(1) },
		func() error { return p.wait("nothing that was printed stays in the page", `!`+row(`\S`)) },
		func() error { // files dropped on it go nowhere (and not to the clipboard of the screen's host)
			return p.wait("files dropped on the terminal are not taken", `(() => { let seen = 0; const see = () => { seen++; };
			  document.addEventListener('drop', see, true); const e = new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() });
			  document.querySelector('#term .view').dispatchEvent(e); document.removeEventListener('drop', see, true); return e.defaultPrevented && seen === 0; })()`)
		},
		func() error {
			return expect(ctx, lines, []check{{"[terminal] connected again", regexp.MustCompile(`^SELFTEST channel open control$`)}})
		},
		func() error { return p.click(termMain) },
		func() error { return p.wait("opened again with the passkey", termOpen) },
		func() error { return p.pageFit("with tmux, the button does not say so", "false") },
		func() error { return p.keys("echo =$X=\r") },
		func() error { return p.wait("it is the same terminal", row(`^=kept=`)) },
		// A short interruption, after which the same connection goes on
		func() error {
			return js(`Object.defineProperty(__pc, 'connectionState', { configurable: true, value: 'disconnected' }), __pc.onconnectionstatechange(), 0`)
		},
		func() error { return p.keys("echo lo''st\r") },
		func() error {
			return p.wait("while the connection is interrupted, the terminal says that nothing is sent", `/not sent/.test(document.querySelector('#term .toast:not([hidden])').textContent)`)
		},
		func() error { return js(`delete __pc.connectionState, __pc.onconnectionstatechange(), 0`) },
		func() error { return p.keys("echo ba''ck\r") },
		func() error {
			return p.wait("what was typed meanwhile does not arrive later", row(`^back`)+` && !`+row(`lost|lo''st`)+` && document.querySelector('#term .toast').hidden`)
		},
		// What the gateway does when it noticed an interruption (rtc/hold.go)
		func() error {
			return p.wait("the page marks in the terminal's channel, too, where the old input ends", `(() => { const c = __ch.terminal, sent = []; c.send = (m) => { sent.push(m); };
			  __ch.control.dispatchEvent(new MessageEvent('message', { data: '{"type":"input_hold","id":7}' })); delete c.send;
			  return sent.filter((m) => m === '{"type":"resume","id":7}').length === 1; })()`)
		},
		func() error {
			return js(`__ch.control.dispatchEvent(new MessageEvent('message', { data: '{"type":"terminal_dropped"}' })), 0`)
		},
		func() error {
			return p.wait("it says that something was not sent", `/meanwhile was not sent/.test(document.querySelector('#term .toast:not([hidden])').textContent)`)
		},
		func() error {
			return js(`(() => { const d = new DataTransfer(); d.setData('text/plain', 'x \u05d0 1 > 2 \u05d1\u200b\n' + 'l\n'.repeat(1200) + 'last');
			  document.querySelector('#term textarea').dispatchEvent(new ClipboardEvent('paste', { clipboardData: d, bubbles: true, cancelable: true })); })(), 0`)
		},
		func() error { // each character is to the right of the one before it
			return p.wait("text to be pasted is shown whole, and in the order in which the shell gets it", `(() => { const v = document.querySelector('#term .preview'), n = v.firstChild.lastChild;
			  const x = [...n.data].map((_, i) => { const r = document.createRange(); r.setStart(n, i); r.setEnd(n, i + 1); return r.getBoundingClientRect().left; });
			  return n.data === 'x \u05d0 1 > 2 \u05d1' && x.every((a, i) => !i || a > x[i - 1]) && /last$/.test(v.textContent) && /^1 invisible/.test(document.querySelector('#term .card .warn').textContent); })()`)
		},
		func() error { return checkNoZoomBoxes(ctx, cdp, "the terminal with text to be pasted") },
		func() error { return p.click(`document.querySelector('#term .card .foot button:last-child')`) },
		// Only the terminal's channel is closed: it takes a new connection for another one
		func() error { return js(`__ch.terminal.close(), 0`) },
		func() error {
			return p.wait("its channel is closed", termCard+` && /interrupted/.test(`+termCard+`.innerText)`)
		},
		func() error { return p.click(termMain) },
		func() error {
			return p.wait("it says how to open it again", termCard+` && /press "Reconnect"/.test(`+termCard+`.innerText)`)
		},
		func() error { return p.click(`document.querySelector('#term .card .foot button:last-child')`) },
		func() error { return p.click(`document.getElementById('reconnect')`) },
		func() error {
			return expect(ctx, lines, []check{{"[terminal] connected once more", regexp.MustCompile(`^SELFTEST channel open control$`)}})
		},
		func() error {
			return p.wait("back to the screen, nothing is left of it", `!document.getElementById('term') && ![...document.body.children].some((e) => e.inert) && document.adoptedStyleSheets.length === 0`)
		},
		func() error { // passwords are typed in terminals: not even how many keys it were is kept
			return p.wait("nothing typed in it is in the input diagnostics", `(() => { const real = window.fetch; let body = null;
			  window.fetch = (u, o) => { if (u === '/api/diag') { body = JSON.parse(o.body); return Promise.reject(new Error('test')); } return real(u, o); };
			  document.getElementById('diag-save').click(); window.fetch = real;
			  return body && Array.isArray(body.events) && body.events.every((e) => !/^Key/.test(e.code || '') && e.key !== 'Enter'); })()`)
		},
	)
	if err != nil {
		return err
	}
	return runTerminalTouch(p, steps)
}

// runTerminalTouch opens the terminal as on a phone.
func runTerminalTouch(p terminalPage, steps func(...func() error) error) error {
	size := func(w, h int) error {
		_, err := p.cdp.call(p.ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": w, "height": h, "deviceScaleFactor": 3, "mobile": true})
		return err
	}
	view := `document.querySelector('#term .view').getBoundingClientRect()`
	at := func(expr string) (x, y float64, err error) {
		v, err := evaluate(p.ctx, p.cdp, `(() => { const r = `+expr+`; return JSON.stringify([r.left + r.width / 2, r.top + r.height / 2]); })()`)
		var a [2]float64
		if err == nil {
			err = json.Unmarshal([]byte(v), &a)
		}
		return a[0], a[1], err
	}
	key := func(code, label string) string {
		return `[...document.querySelectorAll('#term .kbd button')].find((b) => b._key.code === '` + code + `' || b._key.label === '` + label + `').getBoundingClientRect()`
	}
	drag := func(dy float64) error {
		x, y, err := at(view)
		if err != nil {
			return err
		}
		return gesture(p.ctx, p.cdp, [][2]float64{{x, y - dy/2}}, 0, dy, 1, 12)
	}
	first := `(() => { const m = [...document.querySelectorAll('#term .xterm-rows > div')].map((r) => /^(\d+)\s*$/.exec(r.textContent.trim())).find(Boolean); return m ? +m[1] : 0; })()`
	return steps(
		func() error {
			_, err := p.cdp.call(p.ctx, "Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5})
			return err
		},
		func() error { return size(390, 844) },
		func() error { return p.click(`document.getElementById('term-open')`) },
		func() error {
			return p.wait("on a phone: the challenge is there before the button is pressed", termReady)
		},
		func() error { return p.shot("ask") },
		func() error { return p.click(termMain) },
		func() error {
			return p.wait("on a phone: opened, with a keyboard of its own", termOpen+` && document.querySelectorAll('#term .kbd .row').length === 5`)
		},
		func() error { return checkNoZoomBoxes(p.ctx, p.cdp, "the terminal on a phone") },
		func() error {
			return p.pad("x", "Ctrl", "c", "e", "c", "h", "o", "Space", "x", "Backspace", "o", "k", "Enter")
		},
		func() error { return p.wait("typing with it", row(`^ok`)) },
		func() error { return p.pad("x") },
		func() error { // Ctrl stays down while C is typed, as on a real keyboard
			cx, cy, err := at(key("ControlLeft", "Ctrl"))
			if err != nil {
				return err
			}
			x, y, err := at(key("KeyC", "c"))
			if err != nil {
				return err
			}
			for _, s := range []struct {
				typ string
				pts map[int][2]float64
			}{
				{"touchStart", map[int][2]float64{1: {cx, cy}}}, {"touchStart", map[int][2]float64{1: {cx, cy}, 2: {x, y}}},
				{"touchEnd", map[int][2]float64{2: {x, y}}}, {"touchEnd", map[int][2]float64{}}, // (with points, just those)
			} {
				if err := touches(p.ctx, p.cdp, s.typ, s.pts); err != nil {
					return err
				}
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		},
		func() error { return p.pad("e", "c", "h", "o", "Space", "h", "i", "Enter") },
		func() error {
			return p.wait("Ctrl held while a key is typed counts for that key, and not for the next one", row(`^hi`))
		},
		// A busy page, as on a slow phone: the page gets to the touches late, or to a timer before it hears of the lift
		func() error { return p.pad("e", "c", "h", "o") },
		func() error {
			_, err := evaluate(p.ctx, p.cdp, `(() => {
  const keys = document.querySelector('#term .kbd'), layer = document.querySelector('#term .touch');
  const key = (code) => [...keys.querySelectorAll('button')].find((b) => (b._key.mod || b._key.code) === code);
  const busy = (ms) => { const t = performance.now(); while (performance.now() - t < ms); };
  const ev = (type, e) => {
    const r = e.getBoundingClientRect();
    return new PointerEvent(type, { pointerId: 77, pointerType: 'touch', isPrimary: true, bubbles: true, cancelable: true, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 });
  };
  const got = window.__y2BusyTerm = {};
  const ctrl = key('ctrl'), four = ['pointerdown', 'pointerup', 'pointerdown', 'pointerup'].map((type) => ev(type, ctrl));
  four.forEach((e, i) => { if (i === 2) busy(450); keys.dispatchEvent(e); });
  got.ctrl = ctrl.dataset.state;
  const tap = (to, e, then) => { // short, but the page is busy until long after its timer was due
    to.dispatchEvent(ev('pointerdown', e));
    const up = ev('pointerup', e);
    busy(600);
    setTimeout(() => { got.track = got.track || keys.classList.contains('track'); to.dispatchEvent(up); setTimeout(then, 250); }, 0);
  };
  for (const type of ['pointerdown', 'pointerup']) keys.dispatchEvent(ev(type, ctrl)); // lets go of it
  got.off = ctrl.dataset.state;
  tap(keys, key('Space'), () => tap(layer, layer, () => { got.selected = !document.querySelector('#term .selmenu').hidden; got.done = true; }));
})()`)
			return err
		},
		func() error {
			return p.wait("on a busy page: two quick taps lock Ctrl, and a short tap is not a long press",
				`(({ ctrl, off, track, selected, done }) => done && ctrl === 'locked' && off === 'off' && !track && !selected)(window.__y2BusyTerm)`)
		},
		func() error { return p.pad("z", "q", "Enter") },
		func() error { return p.wait("and the space is typed", row(`^zq\s*$`)) },
		func() error { return p.pad("e", "c", "h", "o", "Space", "b", "c") },
		func() error { // from the G key two steps to the left
			x, y, err := at(`[...document.querySelectorAll('#term .kbd button')].find((b) => b._key.label === 'g').getBoundingClientRect()`)
			if err != nil {
				return err
			}
			if err := touchEvent(p.ctx, p.cdp, "touchStart", [2]float64{x, y}); err != nil {
				return err
			}
			for _, d := range []float64{10, 20, 30, 42.5, 55} {
				if err := touchEvent(p.ctx, p.cdp, "touchMove", [2]float64{x - d, y}); err != nil {
					return err
				}
				time.Sleep(20 * time.Millisecond)
			}
			return touchEvent(p.ctx, p.cdp, "touchEnd")
		},
		func() error { return p.pad("a", "Enter") },
		// A shell with a line editor prints abc. The plain ones (dash) take the two arrows into the line; printed again
		// they go back over "bc", and the a replaces the b
		func() error {
			return p.wait("a slide on the keys moves the cursor and types nothing", row(`^(abc|ac)\s*$`))
		},
		func() error { return p.pad("s", "e", "q", "Space", "123", "2", "0", "0", "Enter") },
		func() error { return p.wait("more output than there is room for", row(`^200`)) },
		func() error { return p.shot("phone") },
		func() error { return drag(300) },
		func() error {
			return p.wait("a finger scrolls back, over what is on the host", first+` > 1 && `+first+` < 175`)
		},
		func() error { return drag(300) },
		func() error {
			return p.wait("the button for the newest line comes", `!document.querySelector('#term .newest').hidden`)
		},
		func() error { return p.shot("scrolled") },
		func() error { return p.tap(`document.querySelector('#term .newest')`) },
		func() error {
			return p.wait("and goes back there", row(`^200`)+` && document.querySelector('#term .newest').hidden`)
		},
		func() error { // hold to select
			x, y, err := at(`[...document.querySelectorAll('#term .xterm-rows > div')].find((r) => /^200/.test(r.textContent)).querySelector('span').getBoundingClientRect()`)
			if err != nil {
				return err
			}
			if err := touchEvent(p.ctx, p.cdp, "touchStart", [2]float64{x, y}); err != nil {
				return err
			}
			time.Sleep(600 * time.Millisecond)
			return touchEvent(p.ctx, p.cdp, "touchEnd")
		},
		func() error {
			return p.wait("holding selects, with handles and a menu", `!document.querySelector('#term .selmenu').hidden && !document.querySelector('#term .handle.b').hidden`)
		},
		func() error { return p.shot("selected") },
		func() error { return p.tap(`document.querySelector('#term .selmenu button:last-child')`) },
		func() error { return p.wait("and lets go", `document.querySelector('#term .selmenu').hidden`) },
		func() error { return p.pad("ABC", "\u3042", "k", "a", "n", "j", "i") },
		func() error {
			return p.wait("Japanese: the reading is at the cursor, the candidates in the strip",
				`document.querySelector('#term .compose').textContent === '\u304b\u3093\u3058' && [...document.querySelectorAll('#term .cands button')].some((b) => b.textContent === '\u6f22\u5b57')`)
		},
		func() error { return p.pad("Space") },
		func() error { return p.shot("japanese") },
		func() error { return p.pad("Enter") },
		func() error {
			return p.wait("Enter puts the candidate into the line", row(`[\u3400-\u9fff][\u3040-\u309f\u3400-\u9fff]\s*$`))
		},
		func() error { return p.pad("\u3042", "Ctrl") },
		func() error { return p.shot("ctrl") },
		func() error { return p.pad("c") },
		func() error { return size(844, 390) },
		func() error {
			return p.wait("held sideways, the keyboard is at the side", `document.querySelector('#term').classList.contains('beside')`)
		},
		func() error { return p.shot("sideways") },
		func() error { return p.wait("nothing was against the policy of the page", `__csp.length === 0`) },
		func() error {
			v, err := evaluate(p.ctx, p.cdp, `String([...document.querySelectorAll('#term button')].filter((b) => b.offsetParent && b.scrollWidth > b.clientWidth + 1).map((b) => b.textContent))`)
			if err == nil && strings.Trim(v, ",") != "" {
				err = fmt.Errorf("[terminal] text does not fit into: %s", v)
			}
			return err
		},
		func() error { // closed while Enter is held and repeats
			x, y, err := at(key("Enter", "Enter"))
			if err != nil {
				return err
			}
			if err := touchEvent(p.ctx, p.cdp, "touchStart", [2]float64{x, y}); err != nil {
				return err
			}
			time.Sleep(700 * time.Millisecond)
			_, err = evaluate(p.ctx, p.cdp, `(() => { const send = RTCDataChannel.prototype.send; window.__keys = 0;
			  RTCDataChannel.prototype.send = function (d) { if (this.label === 'terminal' && typeof d !== 'string') __keys++; return send.call(this, d); }; })(), 0`)
			return err
		},
		func() error { return p.wait("a held key repeats", `__keys > 2`) },
		func() error { return p.click(`document.querySelector('#term .bar button')`) },
		func() error { return p.wait("closed", `!document.getElementById('term')`) },
		func() error {
			if _, err := evaluate(p.ctx, p.cdp, `window.__keys = 0`); err != nil {
				return err
			}
			time.Sleep(400 * time.Millisecond)
			if err := touchEvent(p.ctx, p.cdp, "touchEnd"); err != nil {
				return err
			}
			return p.wait("and stops when the terminal is closed", `__keys === 0`)
		},
	)
}
