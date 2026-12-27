//go:build windows

// helper-windows is the Windows helper (IPC v1 over a named pipe; design: docs/HELPER-WINDOWS.md).
//
// Two instances run per console session, started by the launcher service (cmd/y2-remote-launcher) with fixed command
// lines (D6):
//   - -role user: as the signed-in user, on winsta0\Default: capture, input, committed text, cursor
//   - -role secure: as SYSTEM with a restricted token, only while the Winlogon desktop (lock screen, sign-in, UAC) is
//     the input desktop; it never uses the clipboard and types committed text as keystrokes
//
// Each creates its pipe (ipc.PipeName) and accepts only the gateway service account. Capture and
// encoding run in y2-wincap.exe (capture-win/, D7) from the same directory.
//
// Logs go to standard error with key=value attributes.
// TODO: write to the Windows Event Log (Application, source y2-remote) when started by the launcher.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sys/windows"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/clipboard"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/foreground"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/helper"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/indicator"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/keylayout"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/power"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/uia"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// gatewayAccount is the virtual service account of the gateway service.
const gatewayAccount = `NT SERVICE\y2-remote-gateway`

func main() {
	role := flag.String("role", ipc.PipeRoleUser, "user (the signed-in user's desktop) or secure (the Winlogon desktop; runs as SYSTEM)")
	gatewaySID := flag.String("gateway-sid", "", "SID allowed to connect (default: the SID of "+gatewayAccount+")")
	wincap := flag.String("wincap", "", "y2-wincap executable (default: y2-wincap.exe next to this program)")
	fps := flag.Int("fps", 30, "video fps (1-60)")
	bitrate := flag.Int("bitrate", 4000, "target bitrate (kbps)")
	maxWidth := flag.Int("max-width", 0, "if greater than 0, wider frames are scaled down (keeping the aspect ratio)")
	output := flag.String("output", "primary", "monitor to capture: primary or a DXGI output index")
	debug := flag.Bool("debug", false, "write debug logs (input type and non-character key names; never text)")
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if err := run(log, *role, *gatewaySID, *wincap, video.Params{FPS: *fps, BitrateKbps: *bitrate, MaxWidth: *maxWidth,
		Output: *output, FollowInputDesktop: *role == ipc.PipeRoleSecure}); err != nil {
		log.Error("helper stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, role, sidFlag, wincap string, params video.Params) error {
	if role != ipc.PipeRoleUser && role != ipc.PipeRoleSecure {
		return fmt.Errorf("-role must be user or secure (%q)", role)
	}
	if err := params.Validate(); err != nil {
		return err
	}
	secure := role == ipc.PipeRoleSecure
	// Both options are for tests. As SYSTEM, only the gateway service may connect and only the y2-wincap next to this
	// program is started
	if secure && (sidFlag != "" || wincap != "") {
		return errors.New("-gateway-sid and -wincap cannot be used with -role secure")
	}
	sid, err := allowedSID(sidFlag)
	if err != nil {
		return err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return fmt.Errorf("cannot get the session id: %w", err)
	}
	if wincap == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		wincap = filepath.Join(filepath.Dir(exe), "y2-wincap.exe")
	}
	if _, err := os.Stat(wincap); err != nil {
		return fmt.Errorf("y2-wincap not found: %w", err)
	}
	name, err := ipc.PipeName(session, role)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The user helper cannot capture the lock screen or a UAC prompt: y2-wincap fails there, which is not a reason to
	// give up the connection (the secure helper follows the input desktop instead)
	var captureBlocked func() bool
	if !secure {
		captureBlocked = func() bool { s, known := inputDesktopSecure(); return s || !known }
	}
	cfg := helper.Config{
		Secure:   secure,
		Log:      log,
		FPS:      params.FPS,
		MaxWidth: params.MaxWidth,
		NewEncoder: func(onMeta func(cursor.Event)) helper.Encoder {
			return &video.Encoder{Start: video.StartWincap(wincap), Params: params, Log: log, OnCursor: onMeta, Blocked: captureBlocked}
		},
		DetectLayout: keylayout.Detect,
		PasteSettle:  300 * time.Millisecond,
		// measured on Windows 11 Notepad: 20 ms between characters still lost one now and then, 30 ms did not
		UnicodePace: 40 * time.Millisecond,
	}
	if secure {
		st := &desktop.State{}
		go desktop.Poll(ctx, st, 100*time.Millisecond, log)
		cfg.Desktop = st
		cfg.DesktopNow = func() bool {
			secure, known := desktop.Classify(desktop.InputDesktopName())
			return secure && known
		}
		// On the normal desktop the secure helper injects only while an elevated program's window is in front or under
		// the mouse cursor, checked on the injection thread right before each injection (decision D25)
		var target foreground.Target
		elevatedTarget := func() bool {
			front, frontKnown := foreground.AboveMedium()
			under, underKnown := foreground.UnderCursorAboveMedium()
			return target.Update(front, frontKnown, under, underKnown, foreground.Held())
		}
		t := desktop.NewThread(ctx, log, true, elevatedTarget)
		cfg.Sender = &deskSender{ctx: ctx, t: t}
		cfg.ElevatedFront = func() (elevated, known bool) {
			if err := t.Probe(ctx, func(secure bool) {
				if secure {
					elevated, known = false, true
					return
				}
				elevated, known = elevatedTarget(), true
			}); err != nil {
				return false, false
			}
			return elevated, known
		}
	} else {
		cfg.Sender = input.SystemSender{}
		cfg.ForegroundElevated = foreground.Elevated
		cfg.InputDesktopSecure = inputDesktopSecure
		cfg.KeepAwake = power.KeepAwake
		cfg.WakeDisplay = power.WakeDisplay
		cfg.Indicator = func(stop func()) (indicator.Sign, error) {
			w, err := indicator.Open(stop)
			if err != nil {
				return nil, err // not w: a nil *Window is not a nil Sign
			}
			return w, nil
		}
		if w, err := uia.Start(ctx); err != nil {
			log.Warn("password fields cannot be detected; use the key-input field of the client for passwords", "err", err)
		} else {
			cfg.PasswordFocused = w.PasswordFocused
		}
		share := clipboard.NewShare()
		clip, err := clipboard.Open(ctx, share.Changed)
		if err != nil {
			log.Warn("cannot open the clipboard; the clipboard text method and clipboard sharing are not available", "err", err)
		} else {
			cfg.Clipboard = clip
			share.Start(ctx, clip)
			cfg.ClipShare = share
		}
	}

	taken := false
	// waitFree waits a moment after the pipe's name was found taken by another process (false: exiting). Exiting
	// instead would only make the launcher start the helper again and again
	waitFree := func(err error) bool {
		if !taken {
			taken = true
			log.Warn("another process has the name of the helper's pipe; waiting for it to be free", "err", err)
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
			return true
		}
	}
	l, err := ipc.ListenPipe(name, sid)
	// the secure helper's name cannot be taken: failing there means that this process is not an administrator
	for !secure && errors.Is(err, ipc.ErrPipeTaken) {
		if !waitFree(err) {
			return nil
		}
		l, err = ipc.ListenPipe(name, sid)
	}
	if err != nil {
		return err
	}
	taken = false
	go func() { <-ctx.Done(); l.Close() }()
	log.Info("listening", "pipe", name, "role", role, "session", session, "gateway_sid", sid.String(), "wincap", wincap)

	h := helper.New(cfg)
	var busy atomic.Bool
	for {
		c, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			if errors.Is(err, ipc.ErrPipePeer) {
				log.Warn("connection rejected", "err", err)
				continue
			}
			if !secure && errors.Is(err, ipc.ErrPipeTaken) && waitFree(err) {
				continue
			}
			if ctx.Err() != nil {
				break
			}
			return err
		}
		taken = false
		if !busy.CompareAndSwap(false, true) {
			log.Warn("a gateway is already connected; closing the new connection")
			c.Close()
			continue
		}
		go func() {
			defer busy.Store(false)
			_ = h.Serve(ctx, c)
		}()
	}
	for i := 0; i < 50 && busy.Load(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	log.Info("exited")
	return nil
}

// allowedSID returns the SID of the gateway service (or the one given with -gateway-sid, for tests).
func allowedSID(flagValue string) (*windows.SID, error) {
	if flagValue != "" {
		if !ipc.ValidSIDString(flagValue) {
			return nil, fmt.Errorf("invalid -gateway-sid %q", flagValue)
		}
		return windows.StringToSid(flagValue)
	}
	sid, _, _, err := windows.LookupSID("", gatewayAccount)
	if err != nil {
		return nil, fmt.Errorf("cannot look up %s (is the gateway service installed?): %w", gatewayAccount, err)
	}
	return sid, nil
}

// inputDesktopSecure reports, for the user helper, whether the input desktop is not the user's desktop ("Default"):
// the lock screen or a UAC prompt (Winlogon), or the screen saver desktop. The user helper usually cannot open the
// Winlogon desktop at all; that error is "cannot tell" (known false), which clipboard sharing treats as locked.
func inputDesktopSecure() (secure, known bool) {
	name, err := desktop.InputDesktopName()
	if err != nil || name == "" {
		return false, false
	}
	return !strings.EqualFold(name, "Default"), true
}

// deskSender injects on the desktop thread of the secure helper: while the secure desktop is the input desktop, or
// while an elevated program's window is in front of the normal desktop (decision D25). Unicode key events (committed
// text) are injected only in the second case: never on the secure desktop (docs/SECURE-INPUT.md).
type deskSender struct {
	ctx context.Context
	t   *desktop.Thread
}

func (d *deskSender) Send(ev []input.Event) error {
	var err error
	do := d.t.Do
	// Only keyboard events count: a left button release has the flag value of KEYEVENTF_UNICODE, and routing it here
	// made clicks on the secure desktop (UAC prompts, the lock screen) never end
	switch {
	case input.HasUnicode(ev):
		do = d.t.DoOther
	case input.OnlyReleases(ev):
		// releases of what was pressed while an elevated window was in front go out also after it left the front
		do = d.t.DoRelease
	}
	if derr := do(d.ctx, func() { err = input.SystemSender{}.Send(ev) }); derr != nil {
		return notNow(derr)
	}
	return err
}

// notNow marks the refusals that only mean that the user went to another desktop or window: they are not logged where
// other users can read them (helper.go).
func notNow(err error) error {
	if errors.Is(err, desktop.ErrNotSecure) || errors.Is(err, desktop.ErrNotOther) {
		return fmt.Errorf("%w: %w", input.ErrNotNow, err)
	}
	return err
}

func (d *deskSender) Screens() (input.Rect, input.Rect, error) {
	var p, v input.Rect
	var err error
	if derr := d.t.Do(d.ctx, func() { p, v, err = input.SystemSender{}.Screens() }); derr != nil {
		return p, v, derr
	}
	return p, v, err
}

func (d *deskSender) CapsLock() bool {
	on := false
	_ = d.t.Do(d.ctx, func() { on = input.SystemSender{}.CapsLock() })
	return on
}
