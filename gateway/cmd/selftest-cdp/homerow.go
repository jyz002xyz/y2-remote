package main

// The own keyboard's home position (added 2026-12-23): the rows of letters stand against each other as on a real
// keyboard (A 0.25 keys right of Q, Z 0.5 right of A), every key is inside the margins, no label is cut (in English and
// in Japanese), and F and J carry their marks; for each host OS and layout, at the size of the window now.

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

func padHomeRow(ctx context.Context, cdp *client, name, file string) error {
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
			Marks                                   int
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
		}
		minFont = math.Min(minFont, p.MinFont)
		widths = append(widths, fmt.Sprintf("%s %.1f", h.label, p.KeyW))
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestPad(null)`); err != nil { // the host's own again
		return err
	}
	fmt.Printf("  ✔ [home] %s: Q to A 0.25 and A to Z 0.5 keys, inside the margins, no label cut (the smallest %.1f px), F and J marked; letter keys (px): %s\n",
		name, minFont, strings.Join(widths, ", "))
	return nil
}
