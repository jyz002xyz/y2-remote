package main

// ibustest checks, against an isolated ibus-daemon (started by scripts/ibus-sandbox-test.sh with its own D-Bus and
// XDG directories), the registration and switching of the y2-remote-commit engine, committed text, restoring, and the
// state after disconnecting.
// It never touches the real desktop's IBus (the address is passed as an argument).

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
	// Client (in place of an app): create an input context, give it focus and receive CommitText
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
			fmt.Printf("  %s: cannot connect %v\n", label, err)
			return ""
		}
		defer b.Close()
		n, err := b.GlobalEngine()
		fmt.Printf("  %s: global engine=%q err=%v\n", label, n, err)
		return n
	}

	// Set the engine before the test to initEngine (it is an isolated daemon, so it can be set freely).
	// With "dummy", use a test engine (y2-sandbox-before) registered on another connection (in place of another input
	// method)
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
				return fmt.Errorf("initial engine: %w", err)
			}
			time.Sleep(200 * time.Millisecond)
			if n, _ := b.GlobalEngine(); n == initEngine {
				break
			}
		}
		b.Close()
	}
	before := report("before the test")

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
	report("after switching")
	fmt.Println("  engine focus:", ok)
	c := &ibus.Committer{Bus: bus, Switcher: sw, FocusWait: time.Second}
	// Japanese text and an emoji on purpose: committing non-ASCII (UTF-8) text is what this engine is for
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
	fmt.Printf("  committed text received by the client: %q\n", got)
	// The field loses the focus and gets it back at once, as when an app moves it between its windows: the engine has to
	// have the focus afterwards, whatever order the two calls are handled in
	const rounds = 1000
	lost, late := 0, 0 // late: it came after more than 5 ms, which happens on a busy machine
	for range rounds {
		icObj.Go("org.freedesktop.IBus.InputContext.FocusOut", dbus.FlagNoReplyExpected, nil)
		if err := icObj.Call("org.freedesktop.IBus.InputContext.FocusIn", 0).Err; err != nil {
			return fmt.Errorf("FocusIn: %w", err)
		}
		time.Sleep(5 * time.Millisecond)
		if bus.Focused() {
			continue
		}
		time.Sleep(500 * time.Millisecond)
		if bus.Focused() {
			late++
		} else {
			lost++
		}
	}
	fmt.Printf("  focus lost and back %d times: the engine was left without it %d times, and got it late %d times\n", rounds, lost, late)
	if lost > 0 {
		return fmt.Errorf("the engine was left without the focus %d times", lost)
	}
	// The purpose of the field reaches the engine: password (8), free form (0), PIN (9), free form
	for _, purpose := range []uint32{8, 0, 9, 0} {
		v := dbus.MakeVariant(struct{ Purpose, Hints uint32 }{purpose, 0})
		if err := icObj.SetProperty("org.freedesktop.IBus.InputContext.ContentType", v); err != nil {
			return fmt.Errorf("ContentType: %w", err)
		}
		time.Sleep(400 * time.Millisecond)
		if got, want := bus.Password(), purpose != 0; got != want {
			return fmt.Errorf("a field with the purpose %d: password=%v, want %v", purpose, got, want)
		}
	}
	fmt.Println("  password and PIN fields are recognized")
	restored, err := sw.Restore()
	if err != nil {
		return err
	}
	report("right after restoring (connected)")
	time.Sleep(holdAfterRestore)
	report(fmt.Sprintf("%v after restoring (connected)", holdAfterRestore))
	bus.Close()
	time.Sleep(500 * time.Millisecond)
	after := report("0.5 s after disconnecting")
	if restored != "" {
		if d, err := ibus.Dial(addr); err == nil {
			if err := ibus.EnsureEngine(d, restored, 5, 200*time.Millisecond, log); err != nil {
				fmt.Println("  EnsureEngine:", err)
			}
			d.Close()
			after = report("after EnsureEngine")
		}
	}
	fmt.Printf("result: before=%q after=%q committed texts=%d\n", before, after, len(got))
	return nil
}
