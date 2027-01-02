package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// While the browser has zoomed the whole page, a tap is not where the finger is (seen in Safari on an iPhone), so the page
// sends neither the pointer nor the keys, and releases what was held down.

// zoomHold presses and lifts the left button and the key K, in the middle of the visible part.
type zoomHold struct {
	ctx   context.Context
	cdp   *client
	lines <-chan string
}

// mouse sends a mouse event to the middle of the visible part, a little below (the button is at its top).
func (z zoomHold) mouse(typ string, more map[string]any) error {
	v, err := evaluate(z.ctx, z.cdp, `JSON.stringify([visualViewport.width / 2, visualViewport.height * 0.6])`)
	if err != nil {
		return err
	}
	var at [2]float64
	if err := json.Unmarshal([]byte(v), &at); err != nil {
		return err
	}
	ev := map[string]any{"type": typ, "x": at[0], "y": at[1], "button": "left", "clickCount": 1}
	for k, v := range more {
		ev[k] = v
	}
	_, err = z.cdp.call(z.ctx, "Input.dispatchMouseEvent", ev)
	return err
}

func (z zoomHold) key(typ string) error {
	_, err := z.cdp.call(z.ctx, "Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "k", "code": "KeyK", "windowsVirtualKeyCode": 75})
	return err
}

func (z zoomHold) press() error {
	if err := z.mouse("mousePressed", map[string]any{"buttons": 1}); err != nil {
		return err
	}
	return z.key("rawKeyDown")
}

func (z zoomHold) lift() error {
	if err := z.mouse("mouseReleased", map[string]any{"buttons": 0}); err != nil {
		return err
	}
	return z.key("keyUp")
}

// before holds the left button and a key down, before the page is zoomed.
func (z zoomHold) before() error {
	if err := z.press(); err != nil {
		return err
	}
	return expect(z.ctx, z.lines, []check{
		{"[page zoom] the left button is held down", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ .* buttons=\[left\]$`)},
		{"[page zoom] a key is held down", regexp.MustCompile(`^SELFTEST echo KEY KeyK down `)},
	})
}

// during checks the zoomed page: both were released, and nothing more is sent.
func (z zoomHold) during() error {
	if err := expect(z.ctx, z.lines, []check{{"[page zoom] both were released on the computer", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL keys=\[KeyK\] buttons=\[left\]$`)}}); err != nil {
		return err
	}
	if err := z.lift(); err != nil {
		return err
	}
	if _, err := evaluate(z.ctx, z.cdp, `window.__y2Hit = [], window.__y2Hits = (ev) => __y2Hit.push(ev.type + ' ' + (ev.target.id || ev.target.nodeName)),
	  ['pointerdown', 'wheel', 'keydown'].forEach((t) => window.addEventListener(t, __y2Hits, true)), 'ok'`); err != nil {
		return err
	}
	if err := z.press(); err != nil {
		return err
	}
	if err := z.lift(); err != nil {
		return err
	}
	if err := z.mouse("mouseWheel", map[string]any{"button": "none", "deltaX": 0, "deltaY": 120}); err != nil {
		return err
	}
	if err := expectNone(z.ctx, z.lines, "[page zoom] the pointer, the wheel and the keys send nothing", regexp.MustCompile(`^SELFTEST (sent input|echo )`), 500*time.Millisecond); err != nil {
		return err
	}
	// They did arrive in the page, on the video
	v, err := evaluate(z.ctx, z.cdp, `['pointerdown', 'wheel', 'keydown'].forEach((t) => window.removeEventListener(t, __y2Hits, true)), __y2Hit.join(', ')`)
	if err != nil {
		return err
	}
	if !strings.Contains(v, "pointerdown video") || !strings.Contains(v, "wheel video") || !strings.Contains(v, "keydown ") {
		return fmt.Errorf("[page zoom] the page should get a press and the wheel on the video, and a key: %s", v)
	}
	return nil
}

// unannounced checks the moment in which the page is zoomed already, but the browser has not told about it (no resize, no
// scroll): a click is not sent then either.
func (z zoomHold) unannounced() error {
	if _, err := evaluate(z.ctx, z.cdp, `Object.defineProperty(visualViewport, 'width', { configurable: true, get: () => document.documentElement.clientWidth / 2 }), 'ok'`); err != nil {
		return err
	}
	if err := z.press(); err != nil {
		return err
	}
	if err := z.lift(); err != nil {
		return err
	}
	if err := expectNone(z.ctx, z.lines, "[page zoom] before the browser tells about the zoom, a click and a key send nothing", regexp.MustCompile(`^SELFTEST (sent input|echo (BUTTON|KEY|MOTION))`), 500*time.Millisecond); err != nil {
		return err
	}
	_, err := evaluateAwait(z.ctx, z.cdp, `delete visualViewport.width, window.dispatchEvent(new Event('resize')), new Promise((r) => setTimeout(() => r('ok'), 200))`)
	return err
}

// password checks that a password being sent as keystrokes stops for good when the page is zoomed meanwhile, even for a
// moment (a Shift held for the next character was released), and that the reason is shown.
func (z zoomHold) password() error {
	if _, err := evaluateAwait(z.ctx, z.cdp, `(async () => {
	  const i = document.getElementById('kf-input'), wait = (ms) => new Promise((r) => setTimeout(r, ms));
	  i.value = '9'.repeat(128); // no other check types a 9: selftest-chrome.sh counts these presses by it
	  i.form.requestSubmit();
	  await wait(200);
	  Object.defineProperty(visualViewport, 'width', { configurable: true, get: () => document.documentElement.clientWidth / 2 });
	  window.dispatchEvent(new Event('resize'));
	  await wait(200);
	  delete visualViewport.width;
	  window.dispatchEvent(new Event('resize'));
	  return 'ok';
	})()`); err != nil {
		return err
	}
	if err := expect(z.ctx, z.lines, []check{{"[page zoom] sending a password stops", regexp.MustCompile(`^SELFTEST keyfield bad$`)}}); err != nil {
		return err
	}
	if err := expectNone(z.ctx, z.lines, "[page zoom] and does not go on afterwards", regexp.MustCompile(`^SELFTEST sent input key `), 500*time.Millisecond); err != nil {
		return err
	}
	v, err := evaluate(z.ctx, z.cdp, `document.getElementById('kf-status').textContent`)
	if err == nil && !strings.HasPrefix(v, "The page was zoomed while sending") {
		err = fmt.Errorf("[page zoom] the reason should be the zoom: %q", v)
	}
	return err
}

// turned checks widths that do not fit together for less than a frame, as while the device is turned. That is no zoom:
// what is held down stays down.
func (z zoomHold) turned() error {
	if err := z.before(); err != nil {
		return err
	}
	if _, err := evaluate(z.ctx, z.cdp, `Object.defineProperty(visualViewport, 'width', { configurable: true, get: () => document.documentElement.clientWidth / 2 }),
	  window.dispatchEvent(new Event('resize')), delete visualViewport.width, window.dispatchEvent(new Event('resize')), 'ok'`); err != nil {
		return err
	}
	if err := expectNone(z.ctx, z.lines, "[page zoom] while the device is turned, nothing is released", regexp.MustCompile(`^SELFTEST (page zoom input|echo RELEASE_ALL)`), 300*time.Millisecond); err != nil {
		return err
	}
	if err := z.lift(); err != nil {
		return err
	}
	return expect(z.ctx, z.lines, []check{
		{"[page zoom] the left button is lifted as usual", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ .* buttons=\[\]$`)},
		{"[page zoom] and so is the key", regexp.MustCompile(`^SELFTEST echo KEY KeyK up `)},
	})
}

// across checks what begins in the zoomed page and goes on after it: a mouse button that is still down is no press then,
// neither one from before the zoom nor one from during it, and a text composed meanwhile is not sent. The next ones are.
func (z zoomHold) across() error {
	zoom := func(on bool) error {
		js, want := `delete visualViewport.width`, `goes on`
		if on {
			js, want = `Object.defineProperty(visualViewport, 'width', { configurable: true, get: () => document.documentElement.clientWidth / 2 })`, `held`
		}
		if _, err := evaluate(z.ctx, z.cdp, js+`, window.dispatchEvent(new Event('resize')), 'ok'`); err != nil {
			return err
		}
		return expect(z.ctx, z.lines, []check{{"[page zoom] the input " + want, regexp.MustCompile(`^SELFTEST page zoom input ` + want + `$`)}})
	}
	compose := func(typ, text string) error {
		_, err := evaluate(z.ctx, z.cdp, fmt.Sprintf(`document.getElementById('sink').dispatchEvent(new CompositionEvent(%q, { data: %q })), 'ok'`, typ, text))
		return err
	}
	where := func() (string, error) { // the pointer
		return evaluate(z.ctx, z.cdp, `(() => { const s = JSON.parse(window.__y2SelftestNotebook('')); return [s.x, s.y].map((v) => v.toFixed(3)).join(' '); })()`)
	}
	none := regexp.MustCompile(`^SELFTEST (sent input (button|text)|echo (BUTTON|TEXT|MOTION))`)
	for _, before := range []bool{true, false} {
		name := "during the zoom"
		if before {
			name = "before the zoom"
			if err := z.mouse("mousePressed", map[string]any{"buttons": 1}); err != nil {
				return err
			}
			if err := expect(z.ctx, z.lines, []check{{"[page zoom] a button is down " + name, regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ .* buttons=\[left\]$`)}}); err != nil {
				return err
			}
			if err := compose("compositionstart", ""); err != nil {
				return err
			}
		}
		left, err := where()
		if err != nil {
			return err
		}
		if err := zoom(true); err != nil {
			return err
		}
		if !before {
			if err := z.mouse("mousePressed", map[string]any{"buttons": 1}); err != nil {
				return err
			}
			if err := compose("compositionstart", ""); err != nil {
				return err
			}
		}
		if err := zoom(false); err != nil {
			return err
		}
		if now, err := where(); err != nil || now != left {
			return fmt.Errorf("[page zoom] a press %s: the pointer is at %s for the next click, it was left at %s (%v)", name, now, left, err)
		}
		if err := compose("compositionend", "late"); err != nil {
			return err
		}
		if err := expect(z.ctx, z.lines, []check{{"[page zoom] a composed text from " + name + ": the person is told that it is not sent", regexp.MustCompile(`^SELFTEST composed text not sent: zoom$`)}}); err != nil {
			return err
		}
		if err := z.mouse("mouseMoved", map[string]any{"buttons": 1}); err != nil {
			return err
		}
		if err := expectNone(z.ctx, z.lines, "[page zoom] a button and a composed text from "+name+" are not sent after it", regexp.MustCompile(`^SELFTEST (sent input (button|text)|echo (BUTTON|TEXT))`), 300*time.Millisecond); err != nil {
			return err
		}
		if err := z.mouse("mouseReleased", map[string]any{"buttons": 0}); err != nil {
			return err
		}
		if err := expectNone(z.ctx, z.lines, "[page zoom] nor is the end of that press", none, 300*time.Millisecond); err != nil {
			return err
		}
	}
	// The zoom is found only at the end of the composition
	if _, err := evaluate(z.ctx, z.cdp, `(() => { const s = document.getElementById('sink'), c = (t, data) => s.dispatchEvent(new CompositionEvent(t, { data }));
	  c('compositionstart', '');
	  Object.defineProperty(visualViewport, 'width', { configurable: true, get: () => document.documentElement.clientWidth / 2 });
	  c('compositionend', 'late'); return 'ok'; })()`); err != nil {
		return err
	}
	if err := expect(z.ctx, z.lines, []check{
		{"[page zoom] a zoom that is found at the end of a composition: the person is told", regexp.MustCompile(`^SELFTEST composed text not sent: zoom$`)},
		{"[page zoom] and the input is held", regexp.MustCompile(`^SELFTEST page zoom input held$`)},
	}); err != nil {
		return err
	}
	if err := zoom(false); err != nil {
		return err
	}
	// The wheel takes the pointer along: two fingers on the video do not send a motion of their own
	if err := z.scrolled(zoom, where); err != nil {
		return err
	}
	for _, e := range [][2]string{{"compositionstart", ""}, {"compositionend", "next"}} {
		if err := compose(e[0], e[1]); err != nil {
			return err
		}
	}
	return expect(z.ctx, z.lines, []check{{"[page zoom] the next composed text is sent", regexp.MustCompile(`^SELFTEST echo TEXT `)}})
}

// scrolled checks that the pointer stays where two fingers scrolled on the video last, when the page was zoomed since: the
// host's is there, as the wheel takes it along.
func (z zoomHold) scrolled(zoom func(bool) error, where func() (string, error)) error {
	before, err := where()
	if err != nil {
		return err
	}
	v, err := evaluate(z.ctx, z.cdp, `JSON.stringify([innerWidth, innerHeight])`)
	if err != nil {
		return err
	}
	var size [2]float64
	if err := json.Unmarshal([]byte(v), &size); err != nil {
		return err
	}
	x, y := size[0]*0.3, size[1]*0.6
	if err := gesture(z.ctx, z.cdp, [][2]float64{{x, y}, {x + 60, y}}, 0, -80, 1, 8); err != nil {
		return err
	}
	if err := expect(z.ctx, z.lines, []check{{"[page zoom] two fingers scroll on the video", wheelEcho}}); err != nil {
		return err
	}
	time.Sleep(200 * time.Millisecond) // the last of it
	left, err := where()
	if err != nil {
		return err
	}
	if left == before {
		return fmt.Errorf("[page zoom] the scrolling should have moved the pointer from %s", before)
	}
	for _, on := range []bool{true, false} {
		if err := zoom(on); err != nil {
			return err
		}
	}
	if now, err := where(); err != nil || now != left {
		return fmt.Errorf("[page zoom] after scrolling, the pointer is at %s for the next click, it was left at %s (%v)", now, left, err)
	}
	fmt.Printf("  ✔ [page zoom] after scrolling, the next click is where it was scrolled (%s)\n", left)

	// A wheel that could not be sent did not move the host's pointer
	channel := func(js string) error {
		_, err := evaluate(z.ctx, z.cdp, `(() => { const p = RTCDataChannel.prototype; `+js+` return 'ok'; })()`)
		return err
	}
	if err := channel(`window.y2State = Object.getOwnPropertyDescriptor(p, 'readyState'); Object.defineProperty(p, 'readyState', { configurable: true, get: () => 'closing' });`); err != nil {
		return err
	}
	err = gesture(z.ctx, z.cdp, [][2]float64{{x + 40, y - 60}, {x + 100, y - 60}}, 0, -80, 1, 8)
	if err == nil {
		err = expectNone(z.ctx, z.lines, "[page zoom] nothing is sent while the channel is closed", wheelEcho, 300*time.Millisecond)
	}
	moved, werr := where()
	if rerr := channel(`Object.defineProperty(p, 'readyState', window.y2State); delete window.y2State;`); rerr != nil {
		return rerr
	}
	if err != nil {
		return err
	}
	if werr != nil || moved == left {
		return fmt.Errorf("[page zoom] scrolling elsewhere should have moved the page's own pointer from %s (%v)", left, werr)
	}
	for _, on := range []bool{true, false} {
		if err := zoom(on); err != nil {
			return err
		}
	}
	if now, err := where(); err != nil || now != left {
		return fmt.Errorf("[page zoom] after scrolling that was not sent, the pointer is at %s for the next click, the host's is at %s (%v)", now, left, err)
	}
	fmt.Println("  ✔ [page zoom] and where the host's pointer is when the last scrolling was not sent")
	return nil
}

// after checks that all goes on at the usual size.
func (z zoomHold) after() error {
	if err := z.unannounced(); err != nil {
		return err
	}
	if err := z.across(); err != nil {
		return err
	}
	if err := z.turned(); err != nil {
		return err
	}
	if err := z.password(); err != nil {
		return err
	}
	if err := z.press(); err != nil {
		return err
	}
	if err := z.lift(); err != nil {
		return err
	}
	if err := expect(z.ctx, z.lines, []check{
		{"[page zoom] back at the usual size, a click is sent", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ .* buttons=\[left\]$`)},
		{"[page zoom] and ends", regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ .* buttons=\[\]$`)},
		{"[page zoom] and so is a key", regexp.MustCompile(`^SELFTEST echo KEY KeyK down `)},
		{"[page zoom] and its end", regexp.MustCompile(`^SELFTEST echo KEY KeyK up `)},
	}); err != nil {
		return err
	}
	// The clicks left the focus in the input field. The checks that follow start without it: the keyboard button would
	// close the keyboard instead of opening it
	if _, err := evaluate(z.ctx, z.cdp, `document.activeElement.blur(), 'ok'`); err != nil {
		return err
	}
	return expect(z.ctx, z.lines, []check{{"[page zoom] the input field lets go of the focus", regexp.MustCompile(`^SELFTEST echo RELEASE_ALL keys=\[\] buttons=\[\]$`)}})
}
