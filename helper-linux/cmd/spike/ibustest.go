package main

// ibustest は、隔離した ibus-daemon（scripts/ibus-sandbox-test.sh が専用の D-Bus と XDG のディレクトリで起動するもの）に
// 対して、y2-remote-commit のエンジンの登録・切り替え・確定文字列・復元・切断の後の状態を確かめる。
// 実際のデスクトップの IBus には触れない（アドレスは引数で受け取る）。

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
)

func ibusTest(addr, stateDir, initEngine string, holdAfterRestore time.Duration) error {
	// クライアント（アプリの代わり）：入力コンテキストを作ってフォーカスを与え、CommitText を受け取る
	cl, err := dbus.Dial(addr)
	if err != nil {
		return err
	}
	defer cl.Close()
	if err := cl.Auth(nil); err != nil {
		return err
	}
	if err := cl.Hello(); err != nil {
		return err
	}
	var ic dbus.ObjectPath
	if err := cl.Object("org.freedesktop.IBus", "/org/freedesktop/IBus").Call("org.freedesktop.IBus.CreateInputContext", 0, "y2-ibustest").Store(&ic); err != nil {
		return fmt.Errorf("CreateInputContext: %w", err)
	}
	icObj := cl.Object("org.freedesktop.IBus", ic)
	if err := cl.AddMatchSignal(dbus.WithMatchObjectPath(ic)); err != nil {
		return err
	}
	sigs := make(chan *dbus.Signal, 64)
	cl.Signal(sigs)
	// IBUS_CAP_PREEDIT_TEXT|IBUS_CAP_FOCUS
	if err := icObj.Call("org.freedesktop.IBus.InputContext.SetCapabilities", 0, uint32(1|8)).Err; err != nil {
		return fmt.Errorf("SetCapabilities: %w", err)
	}
	if err := icObj.Call("org.freedesktop.IBus.InputContext.FocusIn", 0).Err; err != nil {
		return fmt.Errorf("FocusIn: %w", err)
	}
	plain := func() (*ibus.Bus, error) { return ibus.Connect(addr, nil) }
	report := func(label string) string {
		b, err := plain()
		if err != nil {
			fmt.Printf("  %s: 接続できません %v\n", label, err)
			return ""
		}
		defer b.Close()
		n, err := b.GlobalEngine()
		fmt.Printf("  %s: グローバルエンジン=%q err=%v\n", label, n, err)
		return n
	}

	// 試験前のエンジンを initEngine にする（隔離した daemon なので自由に設定してよい）。
	// "dummy" なら、別の接続で登録した試験用のエンジン（y2-sandbox-before）を使う（ほかの入力メソッドの代わり）
	if initEngine == "dummy" {
		d, err := ibus.ConnectAs(addr, "org.freedesktop.IBus.Y2SandboxBefore", "y2-sandbox-before", nil)
		if err != nil {
			return err
		}
		defer d.Close()
		initEngine = "y2-sandbox-before"
	}
	{
		b, err := plain()
		if err != nil {
			return err
		}
		for i := 0; i < 30; i++ {
			if err := b.SetGlobalEngine(initEngine); err != nil {
				return fmt.Errorf("初期のエンジン: %w", err)
			}
			time.Sleep(200 * time.Millisecond)
			if n, _ := b.GlobalEngine(); n == initEngine {
				break
			}
		}
		b.Close()
	}
	before := report("試験前")

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if os.Getenv("Y2_IBUSTEST_LOG") != "" {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	bus, err := ibus.Connect(addr, nil)
	if err != nil {
		return err
	}
	sw := &ibus.Switcher{API: bus, State: filepath.Join(stateDir, "ibus-engine-before"), Log: log}
	if err := sw.Activate(); err != nil {
		return err
	}
	ok := bus.WaitFocus(2 * time.Second)
	report("切り替え後")
	fmt.Println("  エンジンのフォーカス:", ok)
	c := &ibus.Committer{Bus: bus, Switcher: sw, FocusWait: time.Second}
	for _, t := range []string{"日本語", "漢字かなカナ😀"} {
		if err := c.CommitText(t); err != nil {
			fmt.Println("  CommitText:", err)
		}
	}
	deadline := time.After(time.Second)
	got := []string{}
recv:
	for {
		select {
		case s := <-sigs:
			if s.Name == "org.freedesktop.IBus.InputContext.CommitText" && len(s.Body) == 1 {
				if v, ok := s.Body[0].(dbus.Variant); ok {
					if st, ok := v.Value().([]any); ok && len(st) >= 3 {
						got = append(got, fmt.Sprint(st[2]))
					}
				}
			}
		case <-deadline:
			break recv
		}
	}
	fmt.Printf("  クライアントが受け取った確定文字列: %q\n", got)
	restored, err := sw.Restore()
	if err != nil {
		return err
	}
	report("復元の直後（接続中）")
	time.Sleep(holdAfterRestore)
	report(fmt.Sprintf("復元の %v 後（接続中）", holdAfterRestore))
	bus.Close()
	time.Sleep(500 * time.Millisecond)
	after := report("切断の 0.5 秒後")
	if restored != "" {
		if d, err := ibus.Dial(addr); err == nil {
			if err := ibus.EnsureEngine(d, restored, 5, 200*time.Millisecond, log); err != nil {
				fmt.Println("  EnsureEngine:", err)
			}
			d.Close()
			after = report("EnsureEngine の後")
		}
	}
	fmt.Printf("結果: 前=%q 後=%q 確定文字列=%d 件\n", before, after, len(got))
	return nil
}
