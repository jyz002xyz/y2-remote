package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// runVirtualTest は、helper-linux の仮想モニタのモード（-capture virtual）を seat0 のセッションで確かめる（2026-12-15）。
// ゲートウェイの代わりに helper-linux へ接続し、次の順に進める。
//
//  1. capture_start → 仮想モニタ（Meta-<番号>）が増え、video_info が仮想モニタの大きさになることを確かめる
//  2. ポインタを仮想モニタの中央へ動かす（新しいウィンドウは、ポインタのあるモニタに置かれる。mutter の place.c）。
//     flagDir に ready を作り、スクリプトが Chrome の試験用のウィンドウを開いて next を作るまで待つ
//  3. 試験用のウィンドウが仮想モニタの上にある（screen が仮想モニタの大きさ）ことと、フォーカスを確かめてから、
//     クリック・キー・IBus 方式の確定文字列・release_all・キーフレームの要求を送る（各グループの前にフォーカスを確認）
//  4. capture_stop → 仮想モニタが消えたことを確かめる
//
// 確認できなければ、入力を送らずに中止する（中止すると接続を閉じ、helper-linux が画面共有を止める）。
func runVirtualTest(sock, winDir, flagDir string, wantW, wantH int) error {
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("ハンドシェイク: %w", err)
	}
	defer c.Close()
	if !c.Remote().Has(ipc.CapCaptureOnDemand) {
		return errors.New("helper-linux が capture_on_demand を宣言していません")
	}
	var mu sync.Mutex
	var info string
	keyframes, frames := 0, 0
	go func() {
		for {
			m, err := c.Recv()
			if err != nil {
				return
			}
			mu.Lock()
			switch v := m.(type) {
			case *ipc.VideoFrame:
				frames++
				if v.Keyframe {
					keyframes++
				}
			case *ipc.Control:
				if v.Kind == ipc.CtrlVideoInfo {
					info = fmt.Sprintf("%dx%d@%d %s", v.Width, v.Height, v.FPS, v.Encoder)
					fmt.Println("  helper-linux からの通知 video_info:", info)
				}
			}
			mu.Unlock()
		}
	}()
	counts := func() (int, int) {
		mu.Lock()
		defer mu.Unlock()
		return frames, keyframes
	}
	send := func(m ipc.Message) {
		if err := c.Send(m); err != nil {
			panic(err)
		}
		time.Sleep(60 * time.Millisecond)
	}
	key := func(code string, down bool) { send(&ipc.Key{Code: code, Down: down}) }
	tap := func(code string) { key(code, true); key(code, false) }

	before, err := monitors()
	if err != nil {
		return err
	}
	fmt.Println("モニタ（開始の前）:", before)
	send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	fmt.Println("capture_start を送りました。仮想モニタの作成を待ちます（2 秒）")
	time.Sleep(2 * time.Second)
	during, err := monitors()
	if err != nil {
		return err
	}
	fmt.Println("モニタ（画面共有中）:", during)
	if !strings.Contains(during, "Meta-") || !strings.Contains(during, fmt.Sprintf("%dx%d", wantW, wantH)) {
		return fmt.Errorf("仮想モニタ（%dx%d）が見つかりません。入力は送らずに中止します", wantW, wantH)
	}
	mu.Lock()
	gotInfo := info
	mu.Unlock()
	if !strings.HasPrefix(gotInfo, fmt.Sprintf("%dx%d@", wantW, wantH)) {
		return fmt.Errorf("video_info が仮想モニタの大きさではありません（%q）", gotInfo)
	}
	if f, k := counts(); f == 0 || k == 0 {
		return fmt.Errorf("映像が届いていません（フレーム %d、キーフレーム %d）", f, k)
	}

	fmt.Println("ポインタを仮想モニタの中央へ動かします（クリックはしない）")
	send(&ipc.Motion{X: 0.5, Y: 0.5})
	if err := os.WriteFile(filepath.Join(flagDir, "ready"), nil, 0o600); err != nil {
		return err
	}
	fmt.Println("Chrome の試験用のウィンドウの準備を待ちます（最大 60 秒）")
	if err := waitFile(filepath.Join(flagDir, "next"), 60*time.Second); err != nil {
		return err
	}
	// 仮想モニタの上にあることの確認：キオスクモードの全画面のウィンドウの内側が、仮想モニタの大きさであること。
	// 物理モニタ（拡大率 1.67 の 1536x960）の上なら 1536x960 になる。Chrome（Wayland）の screen は
	// 主モニタの大きさを返すことがある（2026-12-15 の 1 回目で 1536x960）ため、参考として記録するだけにする
	want := fmt.Sprintf("%dx%d", wantW, wantH)
	var inner, scr string
	for i := 0; i < 15; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		v, err := cdpEval(ctx, winDir, "innerWidth+'x'+innerHeight+' '+screen.width+'x'+screen.height")
		cancel()
		if err != nil {
			return err
		}
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return err
		}
		inner, scr, _ = strings.Cut(s, " ")
		if inner == want {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Printf("試験用のウィンドウ：内側 %s、screen %s（参考）\n", inner, scr)
	if inner != want {
		return fmt.Errorf("試験用のウィンドウの内側が仮想モニタの大きさではありません（%s）。入力は送らずに中止します", inner)
	}

	f0, k0 := counts()
	groups := []struct {
		name string
		f    func()
	}{
		{"テキスト欄をクリック（0.30, 0.40）", func() {
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
		}},
		{"右クリック（0.30, 0.50）→ テキスト欄に戻る", func() {
			send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 2})
			send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 0})
			tap("Escape")
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
		}},
		{"ホイール（記録欄、0.80, 0.50）：下 1 ノッチ・上 1 ノッチ", func() {
			send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 120})
			send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: -120})
		}},
		{"キー：h i Shift+a Enter", func() {
			tap("KeyH")
			tap("KeyI")
			key("ShiftLeft", true)
			tap("KeyA")
			key("ShiftLeft", false)
			tap("Enter")
		}},
		{"確定文字列（IBus）：「仮想モニタ」→ Enter →「漢字😀」→ Enter", func() {
			send(&ipc.Text{Text: "仮想モニタ"})
			tap("Enter")
			send(&ipc.Text{Text: "漢字😀"})
			tap("Enter")
		}},
		{"release_all：KeyC を押したまま release_all → Enter", func() {
			key("KeyC", true)
			send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
			tap("Enter")
		}},
		{"キーフレームの要求", func() { send(&ipc.Control{Kind: ipc.CtrlKeyframeRequest}) }},
	}
	for _, g := range groups {
		if ok, err := focused(winDir); err != nil || !ok {
			return fmt.Errorf("試験用のウィンドウにフォーカスがないため中止します（%s の前、err=%v）", g.name, err)
		}
		fmt.Println("送信:", g.name)
		g.f()
		time.Sleep(300 * time.Millisecond)
	}
	time.Sleep(1200 * time.Millisecond)
	f1, k1 := counts()
	fmt.Printf("入力の間の映像：フレーム %d、キーフレーム %d\n", f1-f0, k1-k0)

	send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	fmt.Println("capture_stop を送りました。仮想モニタが消えるのを待ちます（2 秒）")
	time.Sleep(2 * time.Second)
	after, err := monitors()
	if err != nil {
		return err
	}
	fmt.Println("モニタ（終了の後）:", after)
	if strings.Contains(after, "Meta-") {
		return errors.New("画面共有の終了の後も仮想モニタが残っています")
	}
	return nil
}

// monitors は DisplayConfig.GetCurrentState のモニタ（connector と現在のモード、論理モニタの位置）を要約する（読み取りのみ）。
func monitors() (string, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	cs := conn.Object("org.gnome.Mutter.DisplayConfig", "/org/gnome/Mutter/DisplayConfig").
		Call("org.gnome.Mutter.DisplayConfig.GetCurrentState", 0)
	if cs.Err != nil {
		return "", cs.Err
	}
	var parts []string
	mons, _ := cs.Body[1].([][]any)
	for _, m := range mons {
		spec, _ := m[0].([]any)
		name, _ := spec[0].(string)
		size := "?"
		modes, _ := m[1].([][]any)
		for _, md := range modes {
			props, _ := md[6].(map[string]dbus.Variant)
			if cur, _ := props["is-current"].Value().(bool); cur {
				size = fmt.Sprintf("%dx%d", md[1], md[2])
			}
		}
		parts = append(parts, name+" "+size)
	}
	lms, _ := cs.Body[2].([][]any)
	for _, lm := range lms {
		ms, _ := lm[5].([][]any)
		if len(ms) > 0 {
			parts = append(parts, fmt.Sprintf("[%v at %d,%d scale %.3g]", ms[0][0], lm[0], lm[1], lm[2]))
		}
	}
	return strings.Join(parts, ", "), nil
}

func waitFile(p string, d time.Duration) error {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(p); err == nil {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("%s を待ちきれません", p)
}
