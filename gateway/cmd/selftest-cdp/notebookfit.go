package main

// The notebook layout uses the room it has (added 2026-12-22, from the iPhone Duo with the screen split in two):
// with the HUD switch, the video's part is no higher than the video, the rest going to the keyboard and the trackpad;
// in portrait, the side safe areas (the clock at the top) do not narrow the keyboard and the trackpad, and the home
// indicator's margin is mostly given to the trackpad.

import (
	"context"
	"fmt"
	"math"
	"time"
)

const (
	manualSplitH = 464 // 55 % of 844: the top part the HUD switch gives at 390x844
	stageMin     = 120 // web/layout.js STAGE_MIN
	homeFree     = 22  // web/style.css: the part of the bottom safe area left free for the home swipe
	padMargin    = 6   // web/style.css: #nb-pad's margin
)

// notebookManualFit checks that the top part shrank to the video's height (no black bands above and below it), or to
// what the keyboard and the low bar leave.
func notebookManualFit(ctx context.Context, cdp *client, g nbGeom) error {
	name := "390x844 with the HUD switch"
	if g.VidW <= 0 || g.VidH <= 0 || g.Stage == nil {
		return fmt.Errorf("[notebook] %s: no video size (%vx%v)", name, g.VidW, g.VidH)
	}
	want := math.Min(manualSplitH, math.Max(stageMin, math.Ceil(g.W*g.VidH/g.VidW)))
	got := g.Stage.B - g.Stage.T
	// Larger only if the keyboard has all it can use: six rows of KEY_ROW_TALL (56) over the low bar (PAD_SLIM, 56)
	full := math.Abs(g.Kbd.B-g.Kbd.T-6*56) <= 1 && g.Pad.B-g.Pad.T <= 56
	if got < want-1 || got > want+1 && !full {
		return fmt.Errorf("[notebook] %s: the video's part is %.0f px high, want %.0f (the video %vx%v at %.0f px wide)", name, got, want, g.VidW, g.VidH, g.W)
	}
	if err := checkNotebookGeom(g, name, g.Stage.B); err != nil {
		return err
	}
	fmt.Printf("  ✔ [notebook] %s: the video's part is %.0f px (the video needs %.0f, the switch gives %d); the keyboard has %.0f px and the trackpad %.0f px\n",
		name, got, want, manualSplitH, g.Kbd.B-g.Kbd.T, g.Pad.B-g.Pad.T)
	return nil
}

// notebookSafeArea emulates the safe areas of a phone in portrait with the clock at the top right
// (Emulation.setSafeAreaInsetsOverride): the keyboard and the trackpad still use the whole width, and the trackpad
// reaches into the bottom safe area except the part left for the home swipe.
func notebookSafeArea(ctx context.Context, cdp *client) error {
	const top, right, bottom = 47, 59, 34
	set := func(t, r, b float64) error {
		_, err := cdp.call(ctx, "Emulation.setSafeAreaInsetsOverride", map[string]any{"insets": map[string]any{"top": t, "right": r, "bottom": b, "left": 0}})
		if err == nil { // (on a phone they change when it is turned, with a resize)
			_, err = evaluate(ctx, cdp, `(window.dispatchEvent(new Event('resize')), 'ok')`)
		}
		return err
	}
	if err := set(top, right, bottom); err != nil {
		return fmt.Errorf("Emulation.setSafeAreaInsetsOverride: %w", err)
	}
	defer func() { _ = set(0, 0, 0) }()
	time.Sleep(150 * time.Millisecond)
	g, err := notebookGeom(ctx, cdp, "")
	if err != nil {
		return err
	}
	name := fmt.Sprintf("390x844 with safe areas (top %d, right %d, bottom %d)", top, right, bottom)
	wantPadB := g.H - padMargin - math.Max(0, bottom-homeFree)
	switch {
	case math.Abs(g.SaR-right) > 0.5 || math.Abs(g.SaB-bottom) > 0.5:
		return fmt.Errorf("[notebook] %s: the page sees right %.0f, bottom %.0f (the emulation did not take)", name, g.SaR, g.SaB)
	case g.Kbd.L > 1 || g.Kbd.R < g.W-1:
		return fmt.Errorf("[notebook] %s: the keyboard %s does not use the whole width (%.0f)", name, g.Kbd, g.W)
	case g.Pad.R < g.W-padMargin-1 || g.Pad.L > padMargin+1:
		return fmt.Errorf("[notebook] %s: the trackpad %s does not use the whole width (%.0f)", name, g.Pad, g.W)
	case math.Abs(g.Pad.B-wantPadB) > 1:
		return fmt.Errorf("[notebook] %s: the trackpad ends at %.0f, want %.0f (window %.0f)", name, g.Pad.B, wantPadB, g.H)
	}
	if err := checkNotebookGeom(g, name, g.Stage.B); err != nil {
		return err
	}
	fmt.Printf("  ✔ [notebook] %s: the keyboard %s and the trackpad %s use the whole width; the trackpad ends %.0f px above the bottom\n",
		name, g.Kbd, g.Pad, g.H-g.Pad.B)
	return nil
}
