package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// runKeepTest は、IBus の接続を保つ方式を確かめる（2026-12-15）。ゲートウェイの代わりに helper-linux へ 1 本の
// IPC 接続で、画面共有の開始と終了を 2 回くり返す。
//
//	1 回目：端末の試験用のウィンドウ（termDir）。IBus 方式の確定文字列（絵文字を含む）とキー
//	2 回目：Chrome の試験用のウィンドウ（winDir）。IBus 方式 → クリップボード方式に切り替え → IBus 方式に戻す
//
// 各回の終了の 1.5 秒後に、登録しない接続でグローバルエンジンを読んで表示する（読み取りのみ）。
// 1 回目の後は flagDir に cycle1.done を作り、スクリプトが Chrome の試験用のウィンドウを開いて next を作るまで待つ。
// 送る前と各グループの前に、試験用のウィンドウにフォーカスがあることを確かめ、なければ中止する。
func runKeepTest(sock, termDir, winDir, flagDir, clipText string) error {
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("ハンドシェイク: %w", err)
	}
	defer c.Close()
	if !c.Remote().Has(ipc.CapCaptureOnDemand) || !c.Remote().Has(ipc.CapTextMethodSelect) {
		return errors.New("helper-linux が capture_on_demand / text_method_select を宣言していません")
	}
	// 映像は読み捨て、text_method の通知だけを記録する
	var mu sync.Mutex
	var methods []string
	go func() {
		for {
			m, err := c.Recv()
			if err != nil {
				return
			}
			if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlTextMethod {
				s := fmt.Sprintf("%s %v", ctl.Method, ctl.Methods)
				fmt.Println("  helper-linux からの通知 text_method:", s)
				mu.Lock()
				methods = append(methods, s)
				mu.Unlock()
			}
		}
	}()
	lastMethod := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(methods) == 0 {
			return ""
		}
		return methods[len(methods)-1]
	}

	send := func(m ipc.Message) {
		if err := c.Send(m); err != nil {
			panic(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	key := func(code string, down bool) { send(&ipc.Key{Code: code, Down: down}) }
	tap := func(code string) { key(code, true); key(code, false) }
	setMethod := func(m string) error {
		send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: m})
		time.Sleep(300 * time.Millisecond)
		if got := lastMethod(); !strings.HasPrefix(got, m+" ") {
			return fmt.Errorf("確定文字列の入れ方が %s になりません（通知: %q）", m, got)
		}
		return nil
	}

	type group struct {
		name string
		f    func() error
	}
	cycle := func(n int, focusOK func(string) (bool, error), dir string, groups []group) error {
		if ok, err := focusOK(dir); err != nil || !ok {
			return fmt.Errorf("試験用のウィンドウにフォーカスがないため中止します（%d 回目の画面共有の開始の前、err=%v）", n, err)
		}
		send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		fmt.Printf("%d 回目：capture_start を送りました。画面共有と IBus のエンジンの切り替えを待ちます（1.5 秒）\n", n)
		time.Sleep(1500 * time.Millisecond)
		fmt.Printf("  グローバルエンジン（%d 回目の画面共有中）: %s\n", n, readEngine())
		if !strings.HasPrefix(lastMethod(), ipc.TextMethodIBus+" ") {
			return fmt.Errorf("画面共有の開始時の確定文字列の入れ方が ibus ではありません（%q）", lastMethod())
		}
		for _, g := range groups {
			if ok, err := focusOK(dir); err != nil || !ok {
				return fmt.Errorf("試験用のウィンドウにフォーカスがないため中止します（%s の前、err=%v）", g.name, err)
			}
			fmt.Println("送信:", g.name)
			if err := g.f(); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
		}
		send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
		fmt.Printf("%d 回目：capture_stop を送りました（helper-linux はエンジンを戻し、IBus への接続は保つ）\n", n)
		time.Sleep(1500 * time.Millisecond)
		fmt.Printf("  グローバルエンジン（%d 回目の終了の 1.5 秒後）: %s\n", n, readEngine())
		fmt.Printf("  エンジンの一覧の y2-remote-commit（%d 回目の終了後、helper-linux は動作中）: %s\n", n, listed())
		return nil
	}

	err = cycle(1, termFocused, termDir, []group{
		{"キー：h i Enter", func() error { tap("KeyH"); tap("KeyI"); tap("Enter"); return nil }},
		{"確定文字列（IBus）：「日本語」→ Enter →「漢字かなカナ😀」→ Enter", func() error {
			send(&ipc.Text{Text: "日本語"})
			tap("Enter")
			send(&ipc.Text{Text: "漢字かなカナ😀"})
			tap("Enter")
			return nil
		}},
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(flagDir, "cycle1.done"), nil, 0o600); err != nil {
		return err
	}
	fmt.Println("1 回目が終わりました。Chrome の試験用のウィンドウの準備を待ちます（最大 60 秒）")
	next := filepath.Join(flagDir, "next")
	for i := 0; ; i++ {
		if _, err := os.Stat(next); err == nil {
			break
		}
		if i >= 300 {
			return errors.New("Chrome の試験用のウィンドウの準備を待ちきれません")
		}
		time.Sleep(200 * time.Millisecond)
	}

	return cycle(2, focused, winDir, []group{
		{"テキスト欄をクリック（0.30, 0.40）", func() error {
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			return nil
		}},
		{"確定文字列（IBus）：「日本語」→ Enter", func() error {
			send(&ipc.Text{Text: "日本語"})
			tap("Enter")
			return nil
		}},
		{"クリップボード方式に切り替え → 確定文字列「" + clipText + "」→ Enter", func() error {
			if err := setMethod(ipc.TextMethodClipboard); err != nil {
				return err
			}
			send(&ipc.Text{Text: clipText})
			time.Sleep(300 * time.Millisecond)
			tap("Enter")
			return nil
		}},
		{"IBus 方式に戻す → 確定文字列「戻した」→ Enter", func() error {
			if err := setMethod(ipc.TextMethodIBus); err != nil {
				return err
			}
			send(&ipc.Text{Text: "戻した"})
			tap("Enter")
			return nil
		}},
	})
}

// readEngine は、登録しない接続で IBus のグローバルエンジンを読む（読み取りのみ）。
func readEngine() string {
	addr, err := ibus.Address()
	if err != nil {
		return "（読めません: " + err.Error() + "）"
	}
	b, err := ibus.Dial(addr)
	if err != nil {
		return "（読めません: " + err.Error() + "）"
	}
	defer b.Close()
	e, err := b.GlobalEngine()
	if err != nil {
		return "（読めません: " + err.Error() + "）"
	}
	if e == "" {
		return "（未設定）"
	}
	return e
}

// listed は、ibus list-engine の出力に y2-remote-commit があるかを返す（読み取りのみ）。
func listed() string {
	cmd := exec.Command("ibus", "list-engine")
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY=wayland-0")
	out, err := cmd.Output()
	if err != nil {
		return "（ibus list-engine に失敗: " + err.Error() + "）"
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, ibus.EngineName) {
			return "あり（" + strings.TrimSpace(l) + "）"
		}
	}
	return "なし"
}
