package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var checkPractice bool // -practice

// runPractice does every exercise of the practice page (web/practice.js), with fingers and then with a mouse. The script
// around it checks that the gateway saw no connection for it (scripts/selftest-interrupt.sh practice).
func runPractice(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- the practice page")
	wait := func(name, expr string) error {
		last := ""
		for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			v, err := evaluate(ctx, cdp, `(() => { try { return String(!!(`+expr+`)); } catch (e) { return String(e); } })()`)
			if err != nil {
				return fmt.Errorf("[practice] %s: %w", name, err)
			}
			if last = v; v == "true" {
				fmt.Println("  ✔ [practice] " + name)
				return nil
			}
			drainLines(ctx, lines, time.Millisecond)
		}
		state, _ := evaluate(ctx, cdp, `JSON.stringify([location.href, window.Y2Practice && Y2Practice.world.state, document.body.innerText.slice(0, 500)])`)
		return fmt.Errorf("[practice] not in time: %s (%s): %s", name, last, state)
	}
	// at: where a point of the computer's screen (1280x720) is on the page
	at := func(x, y float64) ([2]float64, error) {
		v, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const v = document.getElementById('video'), r = v.getBoundingClientRect(), k = Math.min(r.width / 1280, r.height / 720);
			return JSON.stringify([r.left + (r.width - 1280 * k) / 2 + %f * k, r.top + (r.height - 720 * k) / 2 + %f * k]); })()`, x, y))
		var p [2]float64
		if err == nil {
			err = json.Unmarshal([]byte(v), &p)
		}
		return p, err
	}
	shot := func(name string) error {
		if hudShots == "" {
			return nil
		}
		if err := os.MkdirAll(hudShots, 0o700); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		return saveShot(ctx, cdp, filepath.Join(hudShots, "practice-"+name+".png"))
	}
	open := func(name string) error {
		if _, err := cdp.call(ctx, "Page.navigate", map[string]any{"url": origin(ctx, cdp) + "/practice"}); err != nil {
			return err
		}
		return wait(name, `Y2Practice.world.step() === 'click' && document.getElementById('st-conn').textContent === 'Connected' && !document.getElementById('video').classList.contains('covered')`)
	}
	step := func(id string) string { return `Y2Practice.world.step() === '` + id + `'` }
	steps := func(fs ...func() error) error {
		for _, f := range fs {
			if err := f(); err != nil {
				return err
			}
		}
		return nil
	}
	call := func(method string, params map[string]any) func() error {
		return func() error { _, err := cdp.call(ctx, method, params); return err }
	}
	text := call("Input.insertText", map[string]any{"text": "hello"})
	enter := func() error {
		for _, typ := range []string{"rawKeyDown", "keyUp"} {
			if err := call("Input.dispatchKeyEvent", map[string]any{"type": typ, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13})(); err != nil {
				return err
			}
		}
		return nil
	}

	// ---- fingers ----
	tap := func(x, y float64) func() error {
		return func() error {
			p, err := at(x, y)
			if err != nil {
				return err
			}
			return quickTap(ctx, cdp, p[0], p[1])
		}
	}
	fingers := func(x, y, apart, dx, dy, spread float64) func() error { // apart 0: one finger
		return func() error {
			p, err := at(x, y)
			if err != nil {
				return err
			}
			pts := [][2]float64{p}
			if apart > 0 {
				pts = [][2]float64{{p[0] - apart/2, p[1]}, {p[0] + apart/2, p[1]}}
			}
			return gesture(ctx, cdp, pts, dx, dy, spread, 12)
		}
	}
	err := steps(
		call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 5}),
		call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true}),
		func() error { return open("on a phone: connected to the computer of the page") },
		func() error {
			return wait("learned words cannot be forgotten here, and the button does not say so", `document.getElementById('sug-forget').disabled`)
		},
		func() error { return shot("click") },
		tap(640, 390),
		func() error { return wait("a tap", step("double")) },
		func() error {
			p, err := at(640, 390)
			if err != nil {
				return err
			}
			return doubleTap(ctx, cdp, p, p)
		},
		func() error { return wait("a double tap", step("right")) },
		func() error {
			// The page is busy from before the touch until after the lift, and handles them right after each other
			time.Sleep(500 * time.Millisecond) // not a third tap
			p, err := at(640, 390)
			if err != nil {
				return err
			}
			if _, err := evaluate(ctx, cdp, `(setTimeout(() => { const end = performance.now() + 1200; while (performance.now() < end); }, 0), 'ok')`); err != nil {
				return err
			}
			time.Sleep(100 * time.Millisecond)
			down, err := cdp.send(ctx, "Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": touchPoints(p)})
			if err != nil {
				return err
			}
			time.Sleep(700 * time.Millisecond)
			if err := touchEvent(ctx, cdp, "touchEnd"); err != nil {
				return err
			}
			_, err = down()
			return err
		},
		func() error {
			return wait("holding while the page is busy is a right click", `Y2Practice.world.state.menu`)
		},
		func() error { time.Sleep(500 * time.Millisecond); return nil },
		tap(200, 600),
		func() error { return wait("a tap beside the menu closes it", `!Y2Practice.world.state.menu`) },
		func() error {
			time.Sleep(500 * time.Millisecond) // not a third tap
			p, err := at(640, 390)
			if err != nil {
				return err
			}
			if _, err := evaluate(ctx, cdp, `(window.__y2Down = false, addEventListener('pointerdown', () => { window.__y2Down = true; }, { capture: true, once: true }), 'ok')`); err != nil {
				return err
			}
			return steps(
				func() error { return touchEvent(ctx, cdp, "touchStart", p) },
				func() error { return wait("the finger is down", `window.__y2Down`) }, // on a busy machine later than the call returns
				func() error { time.Sleep(700 * time.Millisecond); return touchEvent(ctx, cdp, "touchEnd") },
			)
		},
		func() error { return wait("holding is a right click", `Y2Practice.world.state.menu`) },
		func() error { return shot("menu") },
		func() error { time.Sleep(700 * time.Millisecond); return nil },
		tap(700, 440),
		func() error { return wait("the menu", step("drag")) },
		func() error {
			a, err := at(260, 400)
			if err != nil {
				return err
			}
			b, err := at(990, 400)
			if err != nil {
				return err
			}
			return gesture(ctx, cdp, [][2]float64{a}, b[0]-a[0], 0, 1, 12)
		},
		func() error { return wait("dragging", step("scroll")) },
		func() error { return shot("scroll") },
		func() error {
			for range 20 {
				if v, _ := evaluate(ctx, cdp, step("scroll")); !strings.Contains(v, "true") {
					break
				}
				if err := fingers(640, 420, 60, 0, -150, 1)(); err != nil {
					return err
				}
			}
			return nil
		},
		func() error { return wait("two fingers scroll", step("zoom")) },
		fingers(620, 400, 40, 0, 0, 5),
		func() error { return wait("two fingers zoom", `!document.getElementById('zoom-reset').hidden`) },
		func() error { return shot("zoom") },
		tap(537, 417),
		func() error { return wait("the 9", step("type")) },
		func() error {
			_, err := evaluate(ctx, cdp, `document.getElementById('zoom-reset').click()`)
			return err
		},
		tap(640, 390),
		func() error { return wait("the field", `Y2Practice.world.state.focus`) },
		func() error {
			return call("Runtime.evaluate", map[string]any{"expression": `document.getElementById('kbd-toggle').click()`, "userGesture": true})()
		},
		text,
		func() error { return wait("typing", `Y2Practice.world.state.text === 'hello'`) },
		func() error { return shot("type") },
		enter,
		func() error { return wait("all of it", step("end")) },
		func() error { return shot("end") },
		call("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": false}),
		call("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1100, "height": 700, "deviceScaleFactor": 1, "mobile": false}),
	)
	if err != nil {
		return err
	}

	// ---- a mouse ----
	mouse := func(typ string, x, y float64, buttons int) func() error {
		return func() error {
			p, err := at(x, y)
			if err != nil {
				return err
			}
			return mouseAt(ctx, cdp, typ, p[0], p[1], buttons)
		}
	}
	click := func(x, y float64) func() error {
		return func() error {
			// The place is found once: "End" leaves the page when it is pressed, and the next one has no video yet
			p, err := at(x, y)
			if err != nil {
				return err
			}
			if err := mouseAt(ctx, cdp, "mousePressed", p[0], p[1], 1); err != nil {
				return err
			}
			return mouseAt(ctx, cdp, "mouseReleased", p[0], p[1], 0)
		}
	}
	return steps(
		func() error { return open("with a mouse: connected to the computer of the page") },
		click(640, 390),
		func() error { return wait("a click", step("double")) },
		click(640, 390), click(640, 390),
		func() error { return wait("a double click", step("right")) },
		func() error { return shot("mouse") },
		click(1060, 56),
		func() error { return wait("skipped", step("drag")) },
		mouse("mousePressed", 260, 400, 1), mouse("mouseMoved", 600, 400, 1), mouse("mouseMoved", 990, 400, 1), mouse("mouseReleased", 990, 400, 0),
		func() error { return wait("dragging with a mouse", step("scroll")) },
		click(1198, 56),
		func() error {
			return wait("\"End\" leads to the computer", `location.pathname === '/' && !window.Y2Practice && document.getElementById('st-conn').textContent === 'Connected'`)
		},
	)
}

// origin is the address of the page without its path.
func origin(ctx context.Context, cdp *client) string {
	v, _ := evaluate(ctx, cdp, `location.origin`)
	return strings.Trim(v, `"`)
}
