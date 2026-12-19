package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"time"
)

// 設定の変更（docs/SETTINGS.md）の確認（-settings-cmd・-settings-url。scripts/test-settings-chrome.sh）。
// 最初の URL で登録・ログイン・映像を確かめた後、-settings-cmd（y2-remotectl で待ち受けのポートを変える）を実行し、
// 新しいポートの -settings-url で、登録し直さずにパスキーでログインできること、端末の既定値（サーバーの client_defaults）を
// 使うこと、確定待ちの帯が出て「この設定を残す」で確定できることを確かめる。

var settingsCmd, settingsURL, settingsWantDefaults string

func runSettings(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("SELFTEST-CDP 設定の変更:", settingsCmd)
	cmd := exec.CommandContext(ctx, "sh", "-c", settingsCmd)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("-settings-cmd が失敗しました: %w", err)
	}
	if _, err := cdp.call(ctx, "Page.navigate", map[string]any{"url": settingsURL}); err != nil {
		return err
	}
	cs := []check{
		{"[設定] 新しいポートで、登録し直さずにパスキーでログイン", regexp.MustCompile(`^SELFTEST login ok admin=true reenroll=0$`)},
		{"[設定] 端末の既定値（サーバーの値）を使った", regexp.MustCompile(`^SELFTEST client_defaults ` + regexp.QuoteMeta(settingsWantDefaults) + `$`)},
		{"[設定] 確定待ちの帯が出た", regexp.MustCompile(`^SELFTEST settings_trial remaining_ms=[1-9][0-9]*$`)},
		{"[設定] WebRTC 接続", regexp.MustCompile(`^SELFTEST state=connected`)},
		{"[設定] 低遅延の再生が既定値（切）に従った", regexp.MustCompile(`^SELFTEST play lowlat=0 playout=0 `)},
	}
	if err := expect(ctx, lines, cs); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := evaluate(ctx, cdp, `document.getElementById('settings-keep').click(), 'clicked'`); err != nil {
		return err
	}
	return expect(ctx, lines, []check{
		{"[設定] 「この設定を残す」で確定した", regexp.MustCompile(`^SELFTEST settings_confirm status=200$`)},
	})
}
