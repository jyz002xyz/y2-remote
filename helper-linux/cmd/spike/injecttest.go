package main

import (
	"fmt"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// runInjectTest はゲートウェイの代わりに helper-linux へ接続し、決まった入力を送る。
// mode=chrome は試験用の Chrome のウィンドウ向け（ポインタ・キー・確定文字列・release_all・切断時の解放）、
// mode=term は端末の試験用のウィンドウ向け（キーと確定文字列だけ。ポインタは送らない）。
// 送る前と各グループの前に、試験用のウィンドウにフォーカスがあることを確かめ、なければ中止する
// （中止すると接続を閉じるので、ヘルパーが押下中のキーとボタンを解放し、IBus のエンジンを戻す）。
func runInjectTest(sock, winDir, mode string) error {
	focusOK := focused
	if mode == "term" {
		focusOK = termFocused
	}
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("ハンドシェイク: %w", err)
	}
	defer c.Close()
	// 映像は読み捨てる（読まないとヘルパーの書き込みが詰まる）
	go func() {
		for {
			if _, err := c.Recv(); err != nil {
				return
			}
		}
	}()

	send := func(m ipc.Message) {
		if err := c.Send(m); err != nil {
			panic(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	key := func(code string, down bool) { send(&ipc.Key{Code: code, Down: down}) }
	tap := func(code string) { key(code, true); key(code, false) }

	if ok, err := focusOK(winDir); err != nil || !ok {
		return fmt.Errorf("試験用のウィンドウにフォーカスがないため中止します（画面共有の開始の前、err=%v）", err)
	}
	if c.Remote().Has(ipc.CapCaptureOnDemand) {
		send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		fmt.Println("capture_start を送りました。画面共有と IBus のエンジンの切り替えを待ちます（1.5 秒）")
		time.Sleep(1500 * time.Millisecond)
	}

	type group struct {
		name string
		f    func()
	}
	var groups []group
	if mode == "term" {
		groups = []group{
			{"キー：h i Enter", func() { tap("KeyH"); tap("KeyI"); tap("Enter") }},
			{"確定文字列：「日本語」→ Enter → 「テキスト」→ Enter", func() {
				send(&ipc.Text{Text: "日本語"})
				tap("Enter")
				send(&ipc.Text{Text: "テキスト"})
				tap("Enter")
			}},
			{"キー：Shift+a、Ctrl+c（端末では 0x03 として届くだけ）、Enter", func() {
				key("ShiftLeft", true)
				tap("KeyA")
				key("ShiftLeft", false)
				key("ControlLeft", true)
				tap("KeyC")
				key("ControlLeft", false)
				tap("Enter")
			}},
			{"確定文字列：「漢字かなカナ😀」→ Enter", func() {
				send(&ipc.Text{Text: "漢字かなカナ😀"})
				tap("Enter")
			}},
		}
	} else {
		groups = []group{
			{"ポインタの移動", func() {
				send(&ipc.Motion{X: 0.5, Y: 0.5})
				send(&ipc.Motion{X: 0.2, Y: 0.2})
			}},
			{"左クリック（テキスト欄、0.30, 0.40）", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			}},
			{"右クリック（0.30, 0.50）", func() {
				send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 2})
				send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 0})
			}},
			{"ホイール（記録欄、0.80, 0.50）：下 1 ノッチ・上 1 ノッチ・細かい量 30", func() {
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 120})
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: -120})
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 30})
			}},
			{"テキスト欄に戻る（左クリック）", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			}},
			{"キー：h i Shift+a 1 Space ろ(IntlRo) Backspace Enter", func() {
				tap("KeyH")
				tap("KeyI")
				key("ShiftLeft", true)
				tap("KeyA")
				key("ShiftLeft", false)
				tap("Digit1")
				tap("Space")
				tap("IntlRo")
				tap("Backspace")
				tap("Enter")
			}},
			{"重複した押下（KeyZ の押下を 2 回、解放を 1 回）", func() {
				key("KeyZ", true)
				key("KeyZ", true)
				key("KeyZ", false)
				tap("Enter")
			}},
			{"確定文字列：「日本語」→ Enter → 「テキスト」→ Enter（確定文字列と Enter の順序）", func() {
				send(&ipc.Text{Text: "日本語"})
				tap("Enter")
				send(&ipc.Text{Text: "テキスト"})
				tap("Enter")
			}},
			{"release_all：KeyC を押したまま release_all", func() {
				key("KeyC", true)
				send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
				tap("Enter")
			}},
			{"IPC 切断時の解放：左ボタンと ControlLeft を押したまま切断", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				key("ControlLeft", true)
			}},
		}
	}
	for _, g := range groups {
		ok, err := focusOK(winDir)
		if err != nil || !ok {
			return fmt.Errorf("試験用のウィンドウにフォーカスがないため中止します（%s の前、err=%v）", g.name, err)
		}
		fmt.Println("送信:", g.name)
		g.f()
		time.Sleep(300 * time.Millisecond)
	}
	if mode == "term" {
		send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
		fmt.Println("capture_stop を送りました（ヘルパーが画面共有を止め、IBus のエンジンを戻すはず）")
		time.Sleep(1500 * time.Millisecond)
		return nil
	}
	fmt.Println("接続を閉じます（ヘルパーが押下中の左ボタンと ControlLeft を解放し、IBus のエンジンを戻すはず）")
	return nil
}
