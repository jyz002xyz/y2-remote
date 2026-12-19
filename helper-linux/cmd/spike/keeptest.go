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

// runKeepTest checks the approach of keeping the IBus connection (2026-12-15). In place of the gateway, it starts and
// stops screen sharing twice over a single IPC connection to helper-linux.
//
//	Cycle 1: the terminal test window (termDir). Committed text via IBus (including an emoji) and keys
//	Cycle 2: the Chrome test window (winDir). IBus -> switch to the clipboard method -> back to IBus
//
// 1.5 seconds after each cycle ends, it reads and shows the global engine over a non-registering connection
// (read-only). After cycle 1 it creates cycle1.done in flagDir and waits until the script opens the Chrome test window
// and creates next. Before sending and before each group it checks that the test window has focus, and aborts if not.
//
// The committed text is Japanese (and an emoji) on purpose: committing non-ASCII text through IBus is what is being
// tested.
func runKeepTest(sock, termDir, winDir, flagDir, clipText string) error {
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	defer c.Close()
	if !c.Remote().Has(ipc.CapCaptureOnDemand) || !c.Remote().Has(ipc.CapTextMethodSelect) {
		return errors.New("helper-linux does not declare capture_on_demand / text_method_select")
	}
	// Discard the video and record only text_method notifications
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
				fmt.Println("  text_method notification from helper-linux:", s)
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
			return fmt.Errorf("text method did not become %s (notification: %q)", m, got)
		}
		return nil
	}

	type group struct {
		name string
		f    func() error
	}
	cycle := func(n int, focusOK func(string) (bool, error), dir string, groups []group) error {
		if ok, err := focusOK(dir); err != nil || !ok {
			return fmt.Errorf("aborting because the test window does not have focus (before starting screen sharing in cycle %d, err=%v)", n, err)
		}
		send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		fmt.Printf("cycle %d: sent capture_start; waiting for screen sharing and the IBus engine switch (1.5 s)\n", n)
		time.Sleep(1500 * time.Millisecond)
		fmt.Printf("  global engine (during screen sharing in cycle %d): %s\n", n, readEngine())
		if !strings.HasPrefix(lastMethod(), ipc.TextMethodIBus+" ") {
			return fmt.Errorf("text method at the start of screen sharing is not ibus (%q)", lastMethod())
		}
		for _, g := range groups {
			if ok, err := focusOK(dir); err != nil || !ok {
				return fmt.Errorf("aborting because the test window does not have focus (before %s, err=%v)", g.name, err)
			}
			fmt.Println("sending:", g.name)
			if err := g.f(); err != nil {
				return err
			}
			time.Sleep(300 * time.Millisecond)
		}
		send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
		fmt.Printf("cycle %d: sent capture_stop (helper-linux restores the engine and keeps the IBus connection)\n", n)
		time.Sleep(1500 * time.Millisecond)
		fmt.Printf("  global engine (1.5 s after cycle %d ended): %s\n", n, readEngine())
		fmt.Printf("  y2-remote-commit in the engine list (after cycle %d ended, helper-linux running): %s\n", n, listed())
		return nil
	}

	err = cycle(1, termFocused, termDir, []group{
		{"keys: h i Enter", func() error { tap("KeyH"); tap("KeyI"); tap("Enter"); return nil }},
		{"committed text (IBus): Japanese word -> Enter -> kanji, kana and an emoji -> Enter", func() error {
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
	fmt.Println("cycle 1 finished; waiting for the Chrome test window to be ready (up to 60 seconds)")
	next := filepath.Join(flagDir, "next")
	for i := 0; ; i++ {
		if _, err := os.Stat(next); err == nil {
			break
		}
		if i >= 300 {
			return errors.New("timed out waiting for the Chrome test window to be ready")
		}
		time.Sleep(200 * time.Millisecond)
	}

	return cycle(2, focused, winDir, []group{
		{"click the text field (0.30, 0.40)", func() error {
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			return nil
		}},
		{"committed text (IBus): Japanese word -> Enter", func() error {
			send(&ipc.Text{Text: "日本語"})
			tap("Enter")
			return nil
		}},
		{"switch to the clipboard method -> committed text " + fmt.Sprintf("%q", clipText) + " -> Enter", func() error {
			if err := setMethod(ipc.TextMethodClipboard); err != nil {
				return err
			}
			send(&ipc.Text{Text: clipText})
			time.Sleep(300 * time.Millisecond)
			tap("Enter")
			return nil
		}},
		{"back to the IBus method -> committed text \"switched back\" -> Enter", func() error {
			if err := setMethod(ipc.TextMethodIBus); err != nil {
				return err
			}
			send(&ipc.Text{Text: "switched back"})
			tap("Enter")
			return nil
		}},
	})
}

// readEngine reads the IBus global engine over a non-registering connection (read-only).
func readEngine() string {
	addr, err := ibus.Address()
	if err != nil {
		return "(cannot read: " + err.Error() + ")"
	}
	b, err := ibus.Dial(addr)
	if err != nil {
		return "(cannot read: " + err.Error() + ")"
	}
	defer b.Close()
	e, err := b.GlobalEngine()
	if err != nil {
		return "(cannot read: " + err.Error() + ")"
	}
	if e == "" {
		return "(none)"
	}
	return e
}

// listed reports whether y2-remote-commit is in the output of ibus list-engine (read-only).
func listed() string {
	cmd := exec.Command("ibus", "list-engine")
	cmd.Env = append(os.Environ(), "WAYLAND_DISPLAY=wayland-0")
	out, err := cmd.Output()
	if err != nil {
		return "(ibus list-engine failed: " + err.Error() + ")"
	}
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, ibus.EngineName) {
			return "yes (" + strings.TrimSpace(l) + ")"
		}
	}
	return "no"
}
