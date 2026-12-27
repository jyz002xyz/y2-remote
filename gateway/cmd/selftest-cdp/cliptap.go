package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var clipByTap bool // -clipboard-by-tap

// runClipboardByTap checks a gateway started with -helper-trust low: what the host copied reaches the browser's
// clipboard only after a tap, also in Chrome, which otherwise copies by itself. The page says so.
func runClipboardByTap(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- a helper that is trusted less: copies from the host need a tap")
	if v, err := evaluate(ctx, cdp, `String(!document.getElementById('st-locks').hidden && document.getElementById('st-locks').textContent.includes('only be unlocked there'))`); err != nil || v != "true" {
		return fmt.Errorf("[locks out] the Status tab does not say that the computer locks itself (got %q, %v)", v, err)
	}
	fmt.Println("  ✔ [locks out] the Status tab says that the computer locks itself")
	const mine = "what this device had copied"
	origin, err := evaluate(ctx, cdp, `location.origin`)
	if err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Browser.grantPermissions", map[string]any{"origin": origin,
		"permissions": []string{"clipboardReadWrite", "clipboardSanitizedWrite"}}); err != nil {
		return fmt.Errorf("Browser.grantPermissions: %w", err)
	}
	if _, err := cdp.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}); err != nil {
		return fmt.Errorf("Emulation.setFocusEmulationEnabled: %w", err)
	}
	if v, err := evaluate(ctx, cdp, `String(window.__y2SelftestClipAuto())`); err != nil || v != "true" {
		return fmt.Errorf("[by tap] this browser should be one that copies automatically (got %q, %v)", v, err)
	}
	st, err := waitClipState(ctx, cdp, "tap", "none")
	if err != nil {
		return err
	}
	fmt.Printf("  ✔ [by tap] the state line says that a button appears (%q)\n", st.Text)
	if _, err := evaluateAwait(ctx, cdp, `navigator.clipboard.writeText('`+mine+`').then(() => 'ok')`); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, pasteTextJS(clipText)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[by tap] the host announced a text", regexp.MustCompile(`^SELFTEST clip available kind=text items=1 secret=false$`)},
	}); err != nil {
		return err
	}
	received := regexp.MustCompile(`^SELFTEST clip received`)
	for quiet := time.After(2 * time.Second); quiet != nil; {
		select {
		case l := <-lines:
			if received.MatchString(strings.TrimSpace(l)) {
				return fmt.Errorf("[by tap] the text was fetched without a tap")
			}
		case <-quiet:
			quiet = nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if got, err := evaluateAwait(ctx, cdp, `navigator.clipboard.readText()`); err != nil || got != mine {
		return fmt.Errorf("[by tap] the browser's clipboard changed without a tap (%v)", err)
	}
	fmt.Println("  ✔ [by tap] nothing was fetched, and the browser's clipboard is unchanged")
	if _, err := waitClipState(ctx, cdp, "tap", "text"); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `(() => { const b = document.getElementById('clip-copy'); const ok = !b.hidden && !document.getElementById('clip-bar').hidden; b.click(); return String(ok); })()`); err != nil || v != "true" {
		return fmt.Errorf("[by tap] the \"Copy to this device\" button is not shown (%v)", err)
	}
	if err := expect(ctx, lines, []check{{"[by tap] fetched after the tap", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)}}); err != nil {
		return err
	}
	if _, err := waitJSAwait(ctx, cdp, `navigator.clipboard.readText()`, clipText, 5*time.Second); err != nil {
		return fmt.Errorf("[by tap] the browser's clipboard does not hold the text after the tap")
	}
	fmt.Println("  ✔ [by tap] the browser's clipboard holds the text")
	return nil
}

// waitJSAwait is waitJS for an expression that gives a promise.
func waitJSAwait(ctx context.Context, cdp *client, expr, want string, d time.Duration) (string, error) {
	for end := time.Now().Add(d); ; time.Sleep(100 * time.Millisecond) {
		v, err := evaluateAwait(ctx, cdp, expr)
		if err == nil && v == want {
			return v, nil
		}
		if time.Now().After(end) {
			return v, fmt.Errorf("not the expected value (%v)", err)
		}
	}
}
