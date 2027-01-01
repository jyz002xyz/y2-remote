package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// A zoom of the whole page (not of the video) that the page did not want: Safari on an iPhone did it in the boxes that
// scroll. Chrome does not do it there, so this checks what the page says about its boxes, and the way back, with a zoom
// that DevTools makes.

type pageFitState struct {
	Scale  float64 `json:"scale"`
	Shown  bool    `json:"shown"`
	Inside bool    `json:"inside"` // the whole button is in the visible part
	W      float64 `json:"w"`      // its width on the screen
	X, Y   float64 // its centre in the window
}

func pageFit(ctx context.Context, cdp *client) (s pageFitState, err error) {
	v, err := evaluate(ctx, cdp, `(() => { const v = visualViewport, e = document.getElementById('page-fit'), r = e.getBoundingClientRect();
	  return JSON.stringify({ scale: v.scale, shown: !e.hidden, w: r.width * v.scale, X: r.left + r.width / 2, Y: r.top + r.height / 2,
	    inside: r.left >= v.offsetLeft - 1 && r.top >= v.offsetTop - 1 && r.right <= v.offsetLeft + v.width + 1 && r.bottom <= v.offsetTop + v.height + 1 }); })()`)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal([]byte(v), &s)
}

func waitPageFit(ctx context.Context, cdp *client, what string, ok func(pageFitState) bool) (pageFitState, error) {
	var s pageFitState
	for range 60 {
		var err error
		if s, err = pageFit(ctx, cdp); err != nil {
			return s, err
		}
		if ok(s) {
			fmt.Printf("  ✔ [page zoom] %s\n", what)
			return s, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return s, fmt.Errorf("[page zoom] not so: %s: %+v", what, s)
}

// checkNoZoomBoxes: every box that can scroll (and takes touches) says itself that it does not zoom, as Safari does not
// ask the elements around it. The details scroll by themselves only while they float.
func checkNoZoomBoxes(ctx context.Context, cdp *client, where string) error {
	v, err := evaluate(ctx, cdp, `(() => { const bad = [], hud = document.getElementById('hud'), floats = hud.classList.contains('details-float');
	  for (const f of [false, true]) { hud.classList.toggle('details-float', f);
	    for (const e of document.querySelectorAll('body *')) { const c = getComputedStyle(e);
	      if (!e.classList.contains('xterm-viewport') /* never shown (web/terminal.css) */ && c.pointerEvents !== 'none' && /auto|scroll/.test(c.overflowX + c.overflowY) && !/^(none|pan-x|pan-y|pan-x pan-y)$/.test(c.touchAction)) bad.push(e.id || e.className || e.nodeName); } }
	  hud.classList.toggle('details-float', floats);
	  return bad.join(' ') || 'none'; })()`)
	if err != nil {
		return err
	}
	if v != "none" {
		return fmt.Errorf("[page zoom] boxes that scroll and let Safari zoom the page (%s): %s", where, v)
	}
	fmt.Printf("  ✔ [page zoom] no box that scrolls lets the page zoom (%s)\n", where)
	return nil
}

func runPageFit(ctx context.Context, cdp *client, lines <-chan string) error {
	hold := zoomHold{ctx, cdp, lines}
	if err := checkNoZoomBoxes(ctx, cdp, "the screen"); err != nil {
		return err
	}
	if s, err := pageFit(ctx, cdp); err != nil {
		return err
	} else if s.Shown || s.Scale != 1 {
		return fmt.Errorf("[page zoom] before the zoom: %+v", s)
	}
	if err := hold.before(); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": 2}); err != nil {
		return err
	}
	s, err := waitPageFit(ctx, cdp, "the button is in the visible part, at its usual size", func(s pageFitState) bool {
		return s.Scale > 1.9 && s.Shown && s.Inside && math.Abs(s.W-220) < 2
	})
	if err != nil {
		return err
	}
	if err := hold.during(); err != nil {
		return err
	}
	for _, t := range []string{"resize", "pageshow"} {
		if _, err := evaluate(ctx, cdp, fmt.Sprintf(`document.getElementById('page-fit').hidden = true, window.dispatchEvent(new Event(%q)), 'ok'`, t)); err != nil {
			return err
		}
		if _, err := waitPageFit(ctx, cdp, "the window's "+t+" shows it, too", func(s pageFitState) bool { return s.Shown }); err != nil {
			return err
		}
	}
	focus, err := activeID(ctx, cdp)
	if err != nil {
		return err
	}
	// Touch events are given from the corner of the visible part, in the page's pixels (DevTools applies the zoom)
	if _, err := evaluate(ctx, cdp, `window.__y2Tapped = 'nothing', window.addEventListener('pointerdown', (ev) => { const e = ev.target.closest('button') || ev.target; window.__y2Tapped = (e.id || e.nodeName) + ' at ' + ev.clientX + ',' + ev.clientY; }, { capture: true, once: true }),
	  window.__y2Went = 'nowhere', navigation.addEventListener('navigate', (ev) => { window.__y2Went = ev.navigationType + ' ' + (ev.destination.url === location.href.replace(/#.*/, '') ? 'here' : ev.destination.url); ev.preventDefault(); }, { once: true }), 'ok'`); err != nil {
		return err
	}
	v, err := evaluate(ctx, cdp, `JSON.stringify([visualViewport.offsetLeft, visualViewport.offsetTop])`)
	if err != nil {
		return err
	}
	var off [2]float64
	if err := json.Unmarshal([]byte(v), &off); err != nil {
		return err
	}
	if err := tapAt(ctx, cdp, s.X-off[0], s.Y-off[1]); err != nil {
		return err
	}
	if v, err = evaluate(ctx, cdp, `window.__y2Tapped`); err != nil {
		return err
	} else if !strings.HasPrefix(v, "page-fit ") {
		return fmt.Errorf("[page zoom] the tap was on %s, not on the button at %.1f,%.1f", v, s.X, s.Y)
	}
	// The page would open itself anew. That is stopped here, as the next checks go on with this one
	for range 40 {
		if v, err = evaluate(ctx, cdp, `window.__y2Went`); err != nil {
			return err
		}
		if v != "nowhere" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if v != "replace here" {
		return fmt.Errorf("[page zoom] after a tap on the button the page went: %s", v)
	}
	fmt.Println("  ✔ [page zoom] a tap on it opens the page anew")
	if _, err := cdp.call(ctx, "Emulation.setPageScaleFactor", map[string]any{"pageScaleFactor": 1}); err != nil {
		return err
	}
	if _, err := waitPageFit(ctx, cdp, "back at the usual size, the button goes away", func(s pageFitState) bool {
		return s.Scale == 1 && !s.Shown
	}); err != nil {
		return err
	}
	if now, err := activeID(ctx, cdp); err != nil {
		return err
	} else if now != focus {
		return errors.New("[page zoom] the tap moved the focus from " + focus + " to " + now)
	}
	return hold.after()
}
