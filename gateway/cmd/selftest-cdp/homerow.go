package main

// The own keyboard's home position (added 2026-12-23): the rows of letters stand against each other as on a real
// keyboard (A 0.25 keys right of Q, Z 0.5 right of A), every key is inside the margins, no label is cut (in English and
// in Japanese), F and J carry their marks, and Enter on jp is one key over two rows; for each host OS and layout, at the size of the window now.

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

const (
	homeTol   = 0.05 // keys
	padSide   = 2.0  // CSS px: the least margin at the left and the right
	padMinKey = 14.0 // CSS px: the least width of a letter key
)

func padHomeRow(ctx context.Context, cdp *client, lines <-chan string, name, file string) error {
	var widths []string
	minFont := math.Inf(1)
	for _, h := range []struct{ label, platform, layout string }{
		{"jp", "linux-wayland", "jp"}, {"us", "linux-wayland", "us"}, {"windows-jp", "windows", "jp"}, {"windows-us", "windows", "us"},
		{"mac-jp", "macos", "jp"}, {"mac-us", "macos", "us"},
	} {
		v, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestPad(%q, %q)`, h.platform, h.layout))
		if err != nil {
			return err
		}
		var p struct {
			OneQ, Qa, Az, KeyW, MinL, MinR, MinFont float64
			Cut                                     []string
			Marks, Enters                           int
			Tall                                    *tallEnter
		}
		if err := json.Unmarshal([]byte(v), &p); err != nil {
			return fmt.Errorf("[home] %s %s: cannot measure the keyboard: %s", name, h.label, v)
		}
		if hudShots != "" {
			time.Sleep(100 * time.Millisecond)
			if err := os.MkdirAll(hudShots, 0o700); err != nil {
				return err
			}
			if err := saveShot(ctx, cdp, filepath.Join(hudShots, fmt.Sprintf("home-%s-%s.png", file, h.label))); err != nil {
				return err
			}
		}
		off := func(got, want float64) bool { return !(math.Abs(got-want) <= homeTol) }
		switch {
		case off(p.OneQ, 0.5) || off(p.Qa, 0.25) || off(p.Az, 0.5):
			return fmt.Errorf("[home] %s %s: 1 to Q %.3f, Q to A %.3f, A to Z %.3f keys to the right (want 0.5, 0.25, 0.5)", name, h.label, p.OneQ, p.Qa, p.Az)
		case p.MinL < padSide || p.MinR < padSide:
			return fmt.Errorf("[home] %s %s: a key is %.1f px from the left or %.1f px from the right edge", name, h.label, p.MinL, p.MinR)
		case len(p.Cut) > 0:
			return fmt.Errorf("[home] %s %s: the labels of %s are cut", name, h.label, strings.Join(p.Cut, ", "))
		case p.KeyW < padMinKey:
			return fmt.Errorf("[home] %s %s: the letter keys are only %.1f px wide", name, h.label, p.KeyW)
		case p.Marks != 2:
			return fmt.Errorf("[home] %s %s: %d of the marks of F and J are drawn", name, h.label, p.Marks)
		case p.Enters != 1 || (p.Tall != nil) != (h.layout == "jp"):
			return fmt.Errorf("[home] %s %s: %d Enter keys, over two rows: %v", name, h.label, p.Enters, p.Tall != nil)
		}
		if p.Tall != nil {
			if err := p.Tall.check(ctx, cdp, lines); err != nil {
				return fmt.Errorf("[home] %s %s: %w", name, h.label, err)
			}
		}
		minFont = math.Min(minFont, p.MinFont)
		widths = append(widths, fmt.Sprintf("%s %.1f", h.label, p.KeyW))
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestPad(null)`); err != nil { // the host's own again
		return err
	}
	fmt.Printf("  ✔ [home] %s: Q to A 0.25 and A to Z 0.5 keys, inside the margins, no label cut (the smallest %.1f px), F and J marked; letter keys (px): %s\n",
		name, minFont, strings.Join(widths, ", "))
	fmt.Printf("  ✔ [home] %s: Enter on jp is one key over two rows (its notch is the key beside it); each touch sends it once, also when the finger slips from one row to the other\n", name)
	return nil
}

// tallEnter is Enter on jp, one key over two rows: points on it and the keys that a finger hits there.
type tallEnter struct {
	At      map[string][2]float64
	Hits    map[string]string
	Covered []string
}

func (e *tallEnter) check(ctx context.Context, cdp *client, lines <-chan string) error {
	want := map[string]string{"up": "k-Enter", "low": "k-Enter", "gap": "k-Enter", "notch": "k-Backslash"}
	for at, id := range want {
		if e.Hits[at] != id {
			return fmt.Errorf("a finger on Enter's %q hits %q, want %q", at, e.Hits[at], id)
		}
	}
	if len(e.Covered) > 0 {
		return fmt.Errorf("Enter covers %s", strings.Join(e.Covered, ", "))
	}
	// Real touches: each of the four points, then a finger that goes down above and lifts below
	drainLines(ctx, lines, 50*time.Millisecond)
	for _, at := range []string{"up", "gap", "low", "notch"} {
		if err := tapAt(ctx, cdp, e.At[at][0], e.At[at][1]); err != nil {
			return err
		}
	}
	// (a slide on the keys must not move the pointer for this)
	if err := setFace(ctx, cdp, "words"); err != nil {
		return err
	}
	pressed := time.Now()
	if err := touches(ctx, cdp, "touchStart", map[int][2]float64{1: e.At["up"]}); err != nil {
		return err
	}
	// (at a finger's speed and resting before the lift: Chrome takes a jump for a fling, and the next tap only stops that)
	const steps = 6
	for s := 1; s <= steps; s++ {
		time.Sleep(16 * time.Millisecond)
		up, low, f := e.At["up"], e.At["low"], float64(min(s, steps-1))/(steps-1)
		if err := touches(ctx, cdp, "touchMove", map[int][2]float64{1: {up[0] + (low[0]-up[0])*f, up[1] + (low[1]-up[1])*f}}); err != nil {
			return err
		}
	}
	time.Sleep(60 * time.Millisecond)
	lit, err := evaluate(ctx, cdp, `[...document.querySelectorAll('#nb-kbd button.down')].map((b) => b.dataset.id).join()`)
	if err != nil {
		return err
	}
	if err := touches(ctx, cdp, "touchEnd", map[int][2]float64{}); err != nil {
		return err
	}
	held := time.Since(pressed)
	if err := setFace(ctx, cdp, "pointer"); err != nil {
		return err
	}
	if lit != "k-Enter" {
		return fmt.Errorf("while a finger is on Enter the keys shown pressed are %q", lit)
	}
	const prefix = "SELFTEST keyrow sent "
	var sent []string
	for t := time.After(300 * time.Millisecond); ; {
		select {
		case l := <-lines:
			if strings.HasPrefix(l, prefix) {
				sent = append(sent, strings.TrimPrefix(l, prefix))
			}
			continue
		case <-ctx.Done():
			return ctx.Err()
		case <-t:
		}
		break
	}
	enter := "Enter:down Enter:up"
	// On a busy machine the last touch can be held longer than the delay before a key repeats (REPEAT_DELAY_MS, 400).
	// The repeats are right then, and only then they are left out here
	if held >= 400*time.Millisecond {
		n := len(sent)
		for n > 5 && sent[n-1] == enter {
			n--
		}
		fmt.Printf("  (the last touch was held for %v: %d repeats left out)\n", held.Round(time.Millisecond), len(sent)-n)
		sent = sent[:n]
	}
	if got, want := strings.Join(sent, ", "), strings.Join([]string{enter, enter, enter, "Backslash:down Backslash:up", enter}, ", "); got != want {
		return fmt.Errorf("the touches on Enter and its notch sent %q, want %q", got, want)
	}
	return nil
}
