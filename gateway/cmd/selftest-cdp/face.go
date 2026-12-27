package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	motionEcho = regexp.MustCompile(`^SELFTEST echo MOTION `)
	leftEcho   = regexp.MustCompile(`^SELFTEST echo BUTTON #\d+ x=[0-9.]+ y=[0-9.]+ buttons=\[left\]`)
	wheelEcho  = regexp.MustCompile(`^SELFTEST echo WHEEL `)
)

// noKeys fails if a key reaches the mock helper within d.
func noKeys(lines <-chan string, name string, d time.Duration) error {
	end := time.After(d)
	for {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, "SELFTEST echo KEY ") {
				return fmt.Errorf("[face] %s: a key was sent (%s)", name, l)
			}
		case <-end:
			fmt.Println("  ✔ [face] " + name + ": no key was sent")
			return nil
		}
	}
}

// notebookFace checks the trackpad on the keys (web/app.js nbFace): while Space is held, and by sliding. The notebook
// layout is on, with the HUD switch.
func notebookFace(ctx context.Context, cdp *client, lines <-chan string) error {
	set := func(id, v string) error {
		_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.getElementById(%q); s.value = %q; s.dispatchEvent(new Event('change')); return 'ok'; })()`, id, v))
		time.Sleep(200 * time.Millisecond)
		return err
	}
	before, err := notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	height := func(r *rect) float64 { return r.B - r.T }
	measure := func(name string) (nbGeom, error) {
		g, err := notebookGeom(ctx, cdp, "")
		if err != nil {
			return g, err
		}
		fmt.Printf("  %s: video %.0f px high, keyboard %.0f, trackpad %.0f\n", name, height(g.Stage), height(g.Kbd), height(g.Pad))
		if g.Kbd.B > g.Pad.T+1 || g.Pad.B > g.H+1 || g.Stage.B > g.Hud.T+1 || g.Outside > 0 || g.ScrollH > g.H+1 {
			return g, fmt.Errorf("[face] %s: the parts do not fit: %+v", name, g)
		}
		return g, nil
	}
	if _, err := measure("apart"); err != nil {
		return err
	}

	// Space held
	if err := set("nb-face", "space"); err != nil {
		return err
	}
	g, err := measure("on the keys, taller keys")
	if err != nil {
		return err
	}
	if height(g.Kbd) <= height(before.Kbd) || height(g.Pad) >= height(before.Pad) {
		return fmt.Errorf("[face] the keys did not get taller")
	}
	if err := set("nb-gain", "video"); err != nil {
		return err
	}
	if g, err = measure("on the keys, larger video"); err != nil {
		return err
	}
	if height(g.Stage) <= height(before.Stage) || height(g.Kbd) != height(before.Kbd) {
		return fmt.Errorf("[face] the video did not get larger")
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	sx, sy, err := padKeyPoint(ctx, cdp, "k-Space")
	if err != nil {
		return err
	}
	tx, ty, err := padKeyPoint(ctx, cdp, "k-KeyT")
	if err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: {sx, sy}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] Space held: the keys are the trackpad", regexp.MustCompile(`^SELFTEST notebook space-pad=true$`)}}); err != nil {
		return err
	}
	if hudShots != "" {
		if err := saveShot(ctx, cdp, hudShots+"/face-space.png"); err != nil {
			return err
		}
	}
	for i := 1; i <= 6; i++ {
		if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {sx + 8*float64(i), sy - 4*float64(i)}}); err != nil {
			return err
		}
		time.Sleep(16 * time.Millisecond)
	}
	hold := [2]float64{sx + 48, sy - 24}
	if err := expect(ctx, lines, []check{{"[face] the finger on Space moved the pointer", motionEcho}}); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: hold, 2: {tx, ty}}); err != nil {
		return err
	}
	time.Sleep(60 * time.Millisecond)
	// (with points, touchEnd lifts just those)
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{2: {tx, ty}}); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a tap on T beside it: left button", leftEcho}}); err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	if err := noKeys(lines, "Space held, slid and tapped beside", 400*time.Millisecond); err != nil {
		return err
	}
	for _, id := range []string{"Space", "KeyT"} {
		if err := tapPadKey(ctx, cdp, "k-"+id); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[face] let go: " + id + " is a key again", keyEcho(id, "down", "")}}); err != nil {
			return err
		}
	}

	// Sliding
	if err := set("nb-face", "slide"); err != nil {
		return err
	}
	if err := set("nb-gain", "keys"); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	if tx, ty, err = padKeyPoint(ctx, cdp, "k-KeyT"); err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 1, tx, ty, 60, 20); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a slide from T moved the pointer", motionEcho}}); err != nil {
		return err
	}
	if err := noKeys(lines, "a slide from T", 300*time.Millisecond); err != nil {
		return err
	}
	if err := padSlide(ctx, cdp, 2, tx, ty, 0, 60); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] two fingers on the keys scrolled", wheelEcho}}); err != nil {
		return err
	}
	if err := noKeys(lines, "a slide of two fingers", 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-KeyT"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a tap on T is still a key", keyEcho("KeyT", "down", "")}}); err != nil {
		return err
	}
	if g, err = notebookGeom(ctx, cdp, ""); err != nil {
		return err
	}
	if err := padTap(ctx, cdp, 1, (g.Pad.L+g.Pad.R)/2, (g.Pad.T+g.Pad.B)/2); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[face] a tap on the bar under the keys: left button", leftEcho}}); err != nil {
		return err
	}

	// Back to the default: everything where it was
	if err := set("nb-face", "apart"); err != nil {
		return err
	}
	if g, err = measure("apart again"); err != nil {
		return err
	}
	if *g.Stage != *before.Stage || *g.Kbd != *before.Kbd || *g.Pad != *before.Pad {
		return fmt.Errorf("[face] the parts are not where they were")
	}
	_, err = evaluate(ctx, cdp, `localStorage.removeItem('y2-remote.notebook.face'), localStorage.removeItem('y2-remote.notebook.gain'), 'ok'`)
	return err
}
