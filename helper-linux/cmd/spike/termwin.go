package main

// 端末の試験用のウィンドウ：Ptyxis（別インスタンス）で、シェルを起動せずに termview を直接実行する。
// termview は端末を raw モードにして、受け取ったバイト列を表示・記録するだけ（Enter を受けても何も実行しない）。
// フォーカスは端末のフォーカス通知（DECSET 1004：ESC [ I / ESC [ O）で知り、ファイルに書く。

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// termviewRun は端末の中で動く。dir/term.log に受け取ったバイト列（16 進）を、dir/focus にフォーカスの状態を書く。
func termviewRun(dir string) error {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer tty.Close()
	stty := func(args ...string) {
		cmd := exec.Command("stty", args...)
		cmd.Stdin = tty
		_ = cmd.Run()
	}
	stty("raw", "-echo")
	defer stty("sane")
	logf, err := os.OpenFile(filepath.Join(dir, "term.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	setFocus := func(s string) { _ = os.WriteFile(filepath.Join(dir, "focus"), []byte(s), 0o600) }
	setFocus("unknown")
	fmt.Fprint(tty, "\x1b[2J\x1b[H\x1b[1;33my2-remote 端末の試験用ウィンドウ（シェルなし。受け取ったバイト列を表示するだけ。試験の後に自動で閉じます）\x1b[0m\r\n\r\n")
	fmt.Fprint(tty, "\x1b[?1004h") // フォーカスの通知を有効にする
	defer fmt.Fprint(tty, "\x1b[?1004l")

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGHUP, os.Interrupt)
	data := make(chan []byte)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := tty.Read(buf)
			if err != nil {
				close(data)
				return
			}
			b := make([]byte, n)
			copy(b, buf[:n])
			data <- b
		}
	}()
	start := time.Now()
	for {
		select {
		case <-sig:
			return nil
		case b, ok := <-data:
			if !ok {
				return nil
			}
			// フォーカスの通知を取り除く
			for {
				if i := strings.Index(string(b), "\x1b[I"); i >= 0 {
					setFocus("in")
					fmt.Fprintf(logf, "%.3f focus in\n", time.Since(start).Seconds())
					b = append(b[:i:i], b[i+3:]...)
					continue
				}
				if i := strings.Index(string(b), "\x1b[O"); i >= 0 {
					setFocus("out")
					fmt.Fprintf(logf, "%.3f focus out\n", time.Since(start).Seconds())
					b = append(b[:i:i], b[i+3:]...)
					continue
				}
				break
			}
			if len(b) == 0 {
				continue
			}
			fmt.Fprintf(logf, "%.3f bytes % x %q\n", time.Since(start).Seconds(), b, b)
			fmt.Fprintf(tty, "受信 %q\r\n", b)
		}
	}
}

// termwinOpen は Ptyxis の別インスタンスで termview を開き、SIGTERM まで保つ。
func termwinOpen(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, "focus"))
	cmd := exec.Command("ptyxis", "--standalone", "--new-window", "--", self, "termview", "-dir", dir)
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY=wayland-0", "XDG_SESSION_TYPE=wayland")
	if err := cmd.Start(); err != nil {
		return err
	}
	fmt.Println("端末の試験用のウィンドウを開きました pid", cmd.Process.Pid)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-sig:
		// termview を先に止め（シェルがないのでウィンドウには何も残らない）、Ptyxis を止める
		_ = exec.Command("pkill", "-TERM", "-f", self+" termview -dir "+dir).Run()
		time.Sleep(300 * time.Millisecond)
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	case err := <-done:
		fmt.Println("端末の試験用のウィンドウが閉じられました", err)
	}
	fmt.Println("端末の試験用のウィンドウを閉じました")
	return nil
}

// termFocused は端末の試験用のウィンドウにフォーカスがあるかを返す。
func termFocused(dir string) (bool, error) {
	b, err := os.ReadFile(filepath.Join(dir, "focus"))
	if err != nil {
		return false, err
	}
	switch string(b) {
	case "in":
		return true, nil
	case "out":
		return false, nil
	}
	return false, errors.New("フォーカスの状態がまだ分かりません")
}

// termwinLog は端末の試験用のウィンドウの記録を表示する。
func termwinLog(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "term.log"))
	if err != nil {
		return err
	}
	fmt.Print(string(b))
	return nil
}
