package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"time"
)

// Settings change check (docs/SETTINGS.md; -settings-cmd and -settings-url; scripts/test-settings-chrome.sh).
// After checking enrollment, login and video at the first URL, run -settings-cmd (changes the listen port with
// y2-remotectl), then at -settings-url on the new port check that the passkey logs in without re-enrolling, that the
// device defaults (the server's client_defaults) are used, and that the pending-confirmation banner appears and
// "Keep these settings" confirms the change. When the expected defaults include lang=en or lang=ja (the server's
// client-language), also check that the page is shown in that language although the browser language may differ.

var settingsCmd, settingsURL, settingsWantDefaults string

var reWantLang = regexp.MustCompile(`(?:^| )lang=(en|ja)(?: |$)`)

func runSettings(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("SELFTEST-CDP settings change:", settingsCmd)
	cmd := exec.CommandContext(ctx, "sh", "-c", settingsCmd)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("-settings-cmd failed: %w", err)
	}
	if _, err := cdp.call(ctx, "Page.navigate", map[string]any{"url": settingsURL}); err != nil {
		return err
	}
	cs := []check{
		{"[settings] logged in with the passkey on the new port without re-enrolling", regexp.MustCompile(`^SELFTEST login ok admin=true reenroll=0$`)},
		{"[settings] used the device defaults (the server's values)", regexp.MustCompile(`^SELFTEST client_defaults ` + regexp.QuoteMeta(settingsWantDefaults) + `$`)},
		{"[settings] the pending-confirmation banner appeared", regexp.MustCompile(`^SELFTEST settings_trial remaining_ms=[1-9][0-9]*$`)},
		{"[settings] WebRTC connection", regexp.MustCompile(`^SELFTEST state=connected`)},
		{"[settings] low-latency playback followed the default (off)", regexp.MustCompile(`^SELFTEST play lowlat=0 playout=0 `)},
	}
	wantLang := ""
	if m := reWantLang.FindStringSubmatch(settingsWantDefaults); m != nil {
		wantLang = m[1]
		if browserLang != "" && wantLang != browserLang {
			cs = append(cs, check{"[settings] the server default switched the display language to " + wantLang,
				regexp.MustCompile(`^SELFTEST lang changed lang=` + wantLang + `$`)})
		}
	}
	if err := expect(ctx, lines, cs); err != nil {
		return err
	}
	if wantLang != "" {
		if err := checkPageLang(ctx, cdp, wantLang, "[settings] the page is shown in the server's default language ("+wantLang+")"); err != nil {
			return err
		}
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := evaluate(ctx, cdp, `document.getElementById('settings-keep').click(), 'clicked'`); err != nil {
		return err
	}
	return expect(ctx, lines, []check{
		{"[settings] \"Keep these settings\" confirmed the change", regexp.MustCompile(`^SELFTEST settings_confirm status=200$`)},
	})
}
