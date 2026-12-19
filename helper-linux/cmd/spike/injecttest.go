package main

import (
	"fmt"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// runInjectTest connects to helper-linux in place of the gateway and sends a fixed sequence of input.
// mode=chrome targets the Chrome test window (pointer, keys, committed text, release_all, release on disconnect);
// mode=term targets the terminal test window (keys and committed text only; no pointer).
// Before sending and before each group it checks that the test window has focus, and aborts if not
// (aborting closes the connection, so the helper releases pressed keys and buttons and restores the IBus engine).
//
// The committed text is Japanese (and an emoji) on purpose: committing non-ASCII text through IBus is what is being
// tested, and scripts/inputtest-helper-linux.sh looks for it in the test window's record.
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
		return fmt.Errorf("handshake: %w", err)
	}
	defer c.Close()
	// Discard the video (if it is not read, the helper's writes block)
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
		return fmt.Errorf("aborting because the test window does not have focus (before starting screen sharing, err=%v)", err)
	}
	if c.Remote().Has(ipc.CapCaptureOnDemand) {
		send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		fmt.Println("sent capture_start; waiting for screen sharing and the IBus engine switch (1.5 s)")
		time.Sleep(1500 * time.Millisecond)
	}

	type group struct {
		name string
		f    func()
	}
	var groups []group
	if mode == "term" {
		groups = []group{
			{"keys: h i Enter", func() { tap("KeyH"); tap("KeyI"); tap("Enter") }},
			{"committed text: Japanese word -> Enter -> katakana word -> Enter", func() {
				send(&ipc.Text{Text: "日本語"})
				tap("Enter")
				send(&ipc.Text{Text: "テキスト"})
				tap("Enter")
			}},
			{"keys: Shift+a, Ctrl+c (only arrives as 0x03 in a terminal), Enter", func() {
				key("ShiftLeft", true)
				tap("KeyA")
				key("ShiftLeft", false)
				key("ControlLeft", true)
				tap("KeyC")
				key("ControlLeft", false)
				tap("Enter")
			}},
			{"committed text: kanji, hiragana, katakana and an emoji -> Enter", func() {
				send(&ipc.Text{Text: "漢字かなカナ😀"})
				tap("Enter")
			}},
		}
	} else {
		groups = []group{
			{"pointer motion", func() {
				send(&ipc.Motion{X: 0.5, Y: 0.5})
				send(&ipc.Motion{X: 0.2, Y: 0.2})
			}},
			{"left click (text field, 0.30, 0.40)", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			}},
			{"right click (0.30, 0.50)", func() {
				send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 2})
				send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 0})
			}},
			{"wheel (log field, 0.80, 0.50): 1 notch down, 1 notch up, fine amount 30", func() {
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 120})
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: -120})
				send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 30})
			}},
			{"back to the text field (left click)", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
			}},
			{"keys: h i Shift+a 1 Space IntlRo Backspace Enter", func() {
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
			{"duplicate press (KeyZ pressed twice, released once)", func() {
				key("KeyZ", true)
				key("KeyZ", true)
				key("KeyZ", false)
				tap("Enter")
			}},
			{"committed text: Japanese word -> Enter -> katakana word -> Enter (order of committed text and Enter)", func() {
				send(&ipc.Text{Text: "日本語"})
				tap("Enter")
				send(&ipc.Text{Text: "テキスト"})
				tap("Enter")
			}},
			{"release_all: release_all while KeyC is held", func() {
				key("KeyC", true)
				send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
				tap("Enter")
			}},
			{"release on IPC disconnect: disconnect while the left button and ControlLeft are held", func() {
				send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
				key("ControlLeft", true)
			}},
		}
	}
	for _, g := range groups {
		ok, err := focusOK(winDir)
		if err != nil || !ok {
			return fmt.Errorf("aborting because the test window does not have focus (before %s, err=%v)", g.name, err)
		}
		fmt.Println("sending:", g.name)
		g.f()
		time.Sleep(300 * time.Millisecond)
	}
	if mode == "term" {
		send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
		fmt.Println("sent capture_stop (the helper should stop screen sharing and restore the IBus engine)")
		time.Sleep(1500 * time.Millisecond)
		return nil
	}
	fmt.Println("closing the connection (the helper should release the held left button and ControlLeft and restore the IBus engine)")
	return nil
}
