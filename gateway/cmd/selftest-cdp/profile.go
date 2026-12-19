package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// ヘッドレス Chrome の一時プロファイル（2026-12-19 に後始末を直した）。
//
// プロファイルは、セルフテスト専用の親ディレクトリ（profileRoot）の下に 1 回ごとに作る。親ディレクトリは
// 環境変数 Y2_SELFTEST_PROFILE_ROOT（scripts/selftest-*.sh は、スクリプトの一時ディレクトリの中を渡す）、
// 未設定なら $TMPDIR/y2-selftest-chrome。
//
// 前は Chrome の本体だけを止めてすぐに消していたため、子プロセス（ネットワークのサービスなど）が止まる前に
// 書いたファイル（Default/Network Persistent State など）でディレクトリが作り直され、/tmp に残った（61 個）。
// 今は Chrome をプロセスグループごと止め、グループのプロセスがすべて終わってから消し、消した後に作り直されて
// いれば消し直す。終わり方（成功・失敗・時間切れ・SIGINT・SIGTERM）にかかわらず、この後始末を通る

// ProfileRootEnv は、一時プロファイルの親ディレクトリを指定する環境変数。
const ProfileRootEnv = "Y2_SELFTEST_PROFILE_ROOT"

func profileRoot() string {
	if r := os.Getenv(ProfileRootEnv); r != "" {
		return r
	}
	return filepath.Join(os.TempDir(), "y2-selftest-chrome")
}

// chromeProc は、起動した Chrome と、その一時プロファイル。
type chromeProc struct {
	cmd     *exec.Cmd
	profile string
}

// startChrome は、専用の親ディレクトリの下に一時プロファイルを作り、Chrome を新しいプロセスグループで起動する。
// 失敗したときも、作ったプロファイルは消してから返す。
func startChrome(ctx context.Context, chromePath string, args []string) (*chromeProc, error) {
	root := profileRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("一時プロファイルの置き場所を作れません: %w", err)
	}
	profile, err := os.MkdirTemp(root, "profile-")
	if err != nil {
		return nil, err
	}
	all := append([]string{"--user-data-dir=" + profile}, args...)
	cmd := exec.Command(chromePath, append(all, "about:blank")...)
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return nil, fmt.Errorf("Chrome を起動できません: %w", err)
	}
	return &chromeProc{cmd: cmd, profile: profile}, nil
}

// stop は、Chrome のプロセスグループをすべて止め、一時プロファイルを消す。何度呼んでもよい。
func (c *chromeProc) stop() {
	if c == nil || c.cmd == nil {
		return
	}
	killGroup(c.cmd)
	_ = c.cmd.Wait()
	// 子プロセス（本体とは別に終わる）がすべて終わるまで待つ（最大 5 秒）
	deadline := time.Now().Add(5 * time.Second)
	for groupAlive(c.cmd) && time.Now().Before(deadline) {
		killGroup(c.cmd)
		time.Sleep(50 * time.Millisecond)
	}
	if groupAlive(c.cmd) {
		fmt.Fprintln(os.Stderr, "警告: Chrome のプロセスが 5 秒たっても終わりません。一時プロファイルを消します")
	}
	for i := 0; i < 5; i++ {
		_ = os.RemoveAll(c.profile)
		time.Sleep(100 * time.Millisecond)
		if _, err := os.Stat(c.profile); errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if _, err := os.Stat(c.profile); err == nil {
		fmt.Fprintln(os.Stderr, "警告: 一時プロファイルを消せませんでした:", c.profile)
	}
	// 親ディレクトリが空になれば消す（ほかの回が使っていれば空ではないので残る）
	_ = os.Remove(filepath.Dir(c.profile))
	c.cmd = nil
}
