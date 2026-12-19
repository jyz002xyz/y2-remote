package main

// Terminal test window: runs termview directly in a separate Ptyxis instance, without starting a shell.
// termview puts the terminal in raw mode and only shows and records the bytes it receives (Enter executes nothing).
// It learns about focus from the terminal's focus reports (DECSET 1004: ESC [ I / ESC [ O) and writes it to a file.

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

// termviewRun runs inside the terminal. It writes the received bytes (hex) to dir/term.log and the focus state to
// dir/focus.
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
	fmt.Fprint(tty, "\x1b[2J\x1b[H\x1b[1;33my2-remote terminal test window (no shell; only shows the bytes it receives; closes automatically after the test)\x1b[0m\r\n\r\n")
	fmt.Fprint(tty, "\x1b[?1004h") // enable focus reports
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
			// Strip focus reports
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
			fmt.Fprintf(tty, "received %q\r\n", b)
		}
	}
}

// termwinOpen opens termview in a separate Ptyxis instance and keeps it until SIGTERM.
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
	fmt.Println("opened the terminal test window pid", cmd.Process.Pid)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-sig:
		// Stop termview first (there is no shell, so nothing is left in the window), then stop Ptyxis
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
		fmt.Println("the terminal test window was closed", err)
	}
	fmt.Println("closed the terminal test window")
	return nil
}

// termFocused reports whether the terminal test window has focus.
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
	return false, errors.New("focus state not known yet")
}

// termwinLog shows the terminal test window's record.
func termwinLog(dir string) error {
	b, err := os.ReadFile(filepath.Join(dir, "term.log"))
	if err != nil {
		return err
	}
	fmt.Print(string(b))
	return nil
}
