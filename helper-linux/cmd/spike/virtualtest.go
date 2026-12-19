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

// runVirtualTest checks helper-linux's virtual monitor mode (-capture virtual) in the seat0 session (2026-12-15).
// It connects to helper-linux in place of the gateway and proceeds in this order:
//
//  1. capture_start -> check that a virtual monitor (Meta-<number>) appears and video_info has the virtual monitor's
//     size
//  2. Move the pointer to the center of the virtual monitor (new windows are placed on the monitor with the pointer;
//     mutter's place.c). Create ready in flagDir and wait until the script opens the Chrome test window and creates next
//  3. After checking that the test window is on the virtual monitor (its size is the virtual monitor's) and has focus,
//     send clicks, keys, committed text via IBus, release_all and a keyframe request (focus is checked before each
//     group)
//  4. capture_stop -> check that the virtual monitor is gone
//
// If a check fails, it aborts without sending input (aborting closes the connection and helper-linux stops screen
// sharing).
func runVirtualTest(sock, winDir, flagDir string, wantW, wantH int) error {
	nc, err := ipc.Dial(sock)
	if err != nil {
		return err
	}
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{}}, 15*time.Second)
	if err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	defer c.Close()
	if !c.Remote().Has(ipc.CapCaptureOnDemand) {
		return errors.New("helper-linux does not declare capture_on_demand")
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
					fmt.Println("  video_info notification from helper-linux:", info)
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
	fmt.Println("monitors (before starting):", before)
	send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	fmt.Println("sent capture_start; waiting for the virtual monitor to be created (2 s)")
	time.Sleep(2 * time.Second)
	during, err := monitors()
	if err != nil {
		return err
	}
	fmt.Println("monitors (during screen sharing):", during)
	if !strings.Contains(during, "Meta-") || !strings.Contains(during, fmt.Sprintf("%dx%d", wantW, wantH)) {
		return fmt.Errorf("virtual monitor (%dx%d) not found; aborting without sending input", wantW, wantH)
	}
	mu.Lock()
	gotInfo := info
	mu.Unlock()
	if !strings.HasPrefix(gotInfo, fmt.Sprintf("%dx%d@", wantW, wantH)) {
		return fmt.Errorf("video_info does not have the virtual monitor's size (%q)", gotInfo)
	}
	if f, k := counts(); f == 0 || k == 0 {
		return fmt.Errorf("no video arriving (frames %d, keyframes %d)", f, k)
	}

	fmt.Println("moving the pointer to the center of the virtual monitor (no click)")
	send(&ipc.Motion{X: 0.5, Y: 0.5})
	if err := os.WriteFile(filepath.Join(flagDir, "ready"), nil, 0o600); err != nil {
		return err
	}
	fmt.Println("waiting for the Chrome test window to be ready (up to 60 seconds)")
	if err := waitFile(filepath.Join(flagDir, "next"), 60*time.Second); err != nil {
		return err
	}
	// Check that it is on the virtual monitor: the inside of the fullscreen kiosk window has the virtual monitor's size.
	// On the physical monitor (1536x960 at scale 1.67) it would be 1536x960. Chrome (Wayland) may report the primary
	// monitor's size as screen (1536x960 in the first run on 2026-12-15), so screen is only recorded for reference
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
	fmt.Printf("test window: inner %s, screen %s (reference)\n", inner, scr)
	if inner != want {
		return fmt.Errorf("the inside of the test window does not have the virtual monitor's size (%s); aborting without sending input", inner)
	}

	f0, k0 := counts()
	groups := []struct {
		name string
		f    func()
	}{
		{"click the text field (0.30, 0.40)", func() {
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
		}},
		{"right click (0.30, 0.50) -> back to the text field", func() {
			send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 2})
			send(&ipc.Button{X: 0.3, Y: 0.5, Buttons: 0})
			tap("Escape")
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 1})
			send(&ipc.Button{X: 0.3, Y: 0.4, Buttons: 0})
		}},
		{"wheel (log field, 0.80, 0.50): 1 notch down, 1 notch up", func() {
			send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: 120})
			send(&ipc.Wheel{X: 0.8, Y: 0.5, DY: -120})
		}},
		{"keys: h i Shift+a Enter", func() {
			tap("KeyH")
			tap("KeyI")
			key("ShiftLeft", true)
			tap("KeyA")
			key("ShiftLeft", false)
			tap("Enter")
		}},
		// Japanese text and an emoji on purpose: committing non-ASCII text through IBus is what is being tested
		{"committed text (IBus): Japanese word -> Enter -> kanji and an emoji -> Enter", func() {
			send(&ipc.Text{Text: "日本語"})
			tap("Enter")
			send(&ipc.Text{Text: "漢字😀"})
			tap("Enter")
		}},
		{"release_all: release_all while KeyC is held -> Enter", func() {
			key("KeyC", true)
			send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
			tap("Enter")
		}},
		{"keyframe request", func() { send(&ipc.Control{Kind: ipc.CtrlKeyframeRequest}) }},
	}
	for _, g := range groups {
		if ok, err := focused(winDir); err != nil || !ok {
			return fmt.Errorf("aborting because the test window does not have focus (before %s, err=%v)", g.name, err)
		}
		fmt.Println("sending:", g.name)
		g.f()
		time.Sleep(300 * time.Millisecond)
	}
	time.Sleep(1200 * time.Millisecond)
	f1, k1 := counts()
	fmt.Printf("video during input: frames %d, keyframes %d\n", f1-f0, k1-k0)

	send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	fmt.Println("sent capture_stop; waiting for the virtual monitor to disappear (2 s)")
	time.Sleep(2 * time.Second)
	after, err := monitors()
	if err != nil {
		return err
	}
	fmt.Println("monitors (after stopping):", after)
	if strings.Contains(after, "Meta-") {
		return errors.New("the virtual monitor is still there after screen sharing stopped")
	}
	return nil
}

// monitors summarizes the monitors from DisplayConfig.GetCurrentState (connector and current mode, logical monitor
// position) (read-only).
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
	return fmt.Errorf("timed out waiting for %s", p)
}
