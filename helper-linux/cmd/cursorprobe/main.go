// cursorprobe は、y2-capture の段階 0 の試作（2026-12-15）の親。Mutter の ScreenCast だけのセッション
// （RemoteDesktop は作らないので、入力を注入する手段を持たない）で仮想モニタを cursor-mode=metadata で取得し、
// PipeWire のノード ID を C の試作（capture/out/y2-cursor-probe）に渡して動かす。試作の標準出力はそのまま出す。
//
//	go run ./cmd/cursorprobe -probe ../capture/out/y2-cursor-probe -seconds 60 [-size 1280x720] [-dump-dir DIR]
//
// 終わるとき（試作の終了、Ctrl-C、セッションが外から閉じられたとき）は、ScreenCast のセッションを止める
// （仮想モニタは消える）。-monitor Meta-0 のように既存のモニタ（常駐の helper の仮想モニタなど）を読むこともできる
// （読むだけで、そのモニタを作ったセッションには触れない）。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
)

const (
	scBus     = "org.gnome.Mutter.ScreenCast"
	scPath    = "/org/gnome/Mutter/ScreenCast"
	scIface   = "org.gnome.Mutter.ScreenCast"
	scSession = "org.gnome.Mutter.ScreenCast.Session"
	scStream  = "org.gnome.Mutter.ScreenCast.Stream"
)

func main() {
	probe := flag.String("probe", "../capture/out/y2-cursor-probe", "C の試作のパス")
	seconds := flag.Int("seconds", 30, "取得する秒数（1〜3600）")
	size := flag.String("size", "1280x720", "仮想モニタの大きさ")
	refresh := flag.Float64("refresh", 30, "仮想モニタのリフレッシュレート")
	cursor := flag.String("cursor", mutter.CursorMetadata, "カーソルの扱い（metadata / embedded / hidden）")
	dumpDir := flag.String("dump-dir", "", "カーソルの形の画像を書くディレクトリ（空なら書かない）")
	monitor := flag.String("monitor", "", "既存のモニタの connector 名（例 Meta-0）。指定すると仮想モニタを作らず、RecordMonitor で読む")
	flag.Parse()
	if err := run(*probe, *seconds, *size, *refresh, *cursor, *dumpDir, *monitor); err != nil {
		fmt.Fprintln(os.Stderr, "cursorprobe:", err)
		os.Exit(1)
	}
}

func run(probe string, seconds int, size string, refresh float64, cursor, dumpDir, monitor string) error {
	if seconds < 1 || seconds > 3600 {
		return errors.New("-seconds は 1〜3600")
	}
	var w, h int
	if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil || w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return fmt.Errorf("-size %q を読めません", size)
	}
	props, err := mutter.VirtualPropertiesCursor(w, h, refresh, cursor)
	if err != nil {
		return err
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("セッションバスに接続できません: %w", err)
	}
	defer conn.Close()

	var sp dbus.ObjectPath
	if err := conn.Object(scBus, scPath).Call(scIface+".CreateSession", 0, map[string]dbus.Variant{}).Store(&sp); err != nil {
		return fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	sess := conn.Object(scBus, sp)
	started := false
	defer func() {
		if started {
			if err := sess.Call(scSession+".Stop", 0).Err; err != nil {
				fmt.Fprintln(os.Stderr, "cursorprobe: Stop:", err)
			} else {
				fmt.Fprintln(os.Stderr, "cursorprobe: ScreenCast のセッションを止めました")
			}
		}
	}()
	var stp dbus.ObjectPath
	if monitor != "" {
		// 既存のモニタを読む（cursor-mode だけを渡す。modes は仮想モニタのためのもの）
		if err := sess.Call(scSession+".RecordMonitor", 0, monitor, map[string]dbus.Variant{
			"cursor-mode": props["cursor-mode"],
		}).Store(&stp); err != nil {
			return fmt.Errorf("RecordMonitor(%q): %w", monitor, err)
		}
	} else if err := sess.Call(scSession+".RecordVirtual", 0, props).Store(&stp); err != nil {
		return fmt.Errorf("RecordVirtual: %w", err)
	}
	sig := make(chan *dbus.Signal, 16)
	conn.Signal(sig)
	for _, m := range [][]dbus.MatchOption{
		{dbus.WithMatchObjectPath(stp), dbus.WithMatchInterface(scStream)},
		{dbus.WithMatchObjectPath(sp), dbus.WithMatchInterface(scSession)},
	} {
		if err := conn.AddMatchSignal(m...); err != nil {
			return err
		}
	}
	if err := sess.Call(scSession+".Start", 0).Err; err != nil {
		return fmt.Errorf("ScreenCast.Session.Start: %w", err)
	}
	started = true

	var node uint32
	timeout := time.After(10 * time.Second)
wait:
	for {
		select {
		case v := <-sig:
			if v.Path == stp && v.Name == scStream+".PipeWireStreamAdded" && len(v.Body) == 1 {
				node, _ = v.Body[0].(uint32)
				break wait
			}
			if v.Path == sp && v.Name == scSession+".Closed" {
				started = false
				return errors.New("開始の直後にセッションが閉じられました")
			}
		case <-timeout:
			return errors.New("PipeWire のストリームが 10 秒以内に通知されません")
		}
	}
	if monitor != "" {
		fmt.Fprintf(os.Stderr, "cursorprobe: モニタ %s、cursor-mode=%s、PipeWire のノード %d\n", monitor, cursor, node)
	} else {
		fmt.Fprintf(os.Stderr, "cursorprobe: 仮想モニタ %dx%d、cursor-mode=%s、PipeWire のノード %d\n", w, h, cursor, node)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := []string{"--node", strconv.FormatUint(uint64(node), 10), "--seconds", strconv.Itoa(seconds)}
	if dumpDir != "" {
		args = append(args, "--dump-dir", dumpDir)
	}
	cmd := exec.Command(probe, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
		case v := <-sig:
			if v.Path == sp && v.Name == scSession+".Closed" {
				fmt.Fprintln(os.Stderr, "cursorprobe: セッションが外から閉じられました")
				started = false
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		}
	}
}
