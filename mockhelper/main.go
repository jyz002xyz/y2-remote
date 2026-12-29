// mockhelper is a mock that runs in place of the real helper (IPC v1).
// It sends ffmpeg's test video (testsrc2) as H.264 and prints received input events to standard output.
// It tracks held keys and buttons, and prints that it "released" them when it receives release_all or when IPC is
// closed (the real helper actually injects release events at that point). It never captures the screen or injects
// input.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// textMethods is -text-methods (the list reported as methods for inserting committed text).
var textMethods []string

// imeReverted is -ime-reverted (each time committed text is received, pretend the host input source was switched
// back and send ime_reverted; used to check that the client shows the notice only once per connection; added
// 2026-12-19)
var imeReverted bool

// textUndelivered is -text-undelivered (each time committed text is received, pretend that no text input had the
// focus on the host and send text_undelivered; added 2026-12-21)
var textUndelivered bool

// helloPlatform is -platform (the platform reported in HELLO; the client chooses its key row labels by it)
var helloPlatform string

// inputBlockedKey is -input-blocked-key (each press of this key code toggles CONTROL input_blocked, as the Windows
// helper reports an elevated foreground window; the key itself is handled like any other key; added 2026-12-20)
var inputBlockedKey string

// captureClosedKey is -capture-closed-key (each press of this key code sends CONTROL capture_closed, as if screen
// sharing was stopped on the host; the video goes on, so that a client that still shows it is noticed)
var captureClosedKey string

// holdCursorKey is -hold-cursor-key (this key code ends the pretended host-side moves of the cursor on this connection).
// With a mouse the page puts the text being composed next to the host cursor, so a check of that position fails when the
// cursor moves by itself in between.
var holdCursorKey string

// naturalScroll is -natural-scroll (the host scroll direction reported with scroll_pref).
var naturalScroll bool

// hostLayout is -host-layout (the keyboard layout reported in HELLO).
var hostLayout string

// clipboardOn is -clipboard (declare the clipboard capability and share clipboard content in memory).
// clipboardFiles is -clipboard-files (also declare clipboard_files; off simulates a helper that shares text and
// images only, like the Windows helper).
// inputScene is -input-scene (declare secure_input and report this scene; empty: not declared). passwordKey
// is -password-key (switches between the scenes normal and password).
// inputCounts is -input-counts (declare input_counts and count keys and text).
// noFrames is -no-frames (screen sharing starts but no video frame is ever sent).
var (
	clipboardOn    bool
	clipboardFiles bool
	inputScene     string
	passwordKey    string
	inputCounts    bool
	noFrames       bool
	fitScreen      bool   // -fit-screen (declare fit_screen: the video gets the size that the client asks for)
	noPicture      string // -no-picture (the reason to report with no_picture; empty: none)
	soundOn        bool   // -sound (declare sound and send a tone when asked; sound.go)
	locksOut       bool   // -locks-out
	textFields     bool   // -text-fields
)

// cursorModes is -cursor (the list of drawing modes reported with cursor_mode; if empty, cursor_metadata is not
// declared).
// cursorHostMove is -cursor-host-move (the interval at which the cursor pretends to move on the host side).
var (
	cursorModes    []string
	cursorHostMove time.Duration
)

func main() {
	defSock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sock := flag.String("socket", defSock, "IPC socket to listen on")
	ffmpeg := flag.String("ffmpeg", "ffmpeg", "ffmpeg executable")
	width := flag.Int("width", 1280, "video width")
	height := flag.Int("height", 720, "video height")
	fps := flag.Int("fps", 30, "frame rate")
	debug := flag.Bool("debug", false, "enable debug logging")
	methods := flag.String("text-methods", "ibus,clipboard", "methods to report for inserting committed text (the first is the default; e.g. clipboard simulates \"IBus not available\")")
	flag.BoolVar(&imeReverted, "ime-reverted", false, "send ime_reverted (host input source switched back) each time committed text is received")
	flag.BoolVar(&textUndelivered, "text-undelivered", false, "send text_undelivered (no focused text input on the host) each time committed text is received")
	flag.StringVar(&helloPlatform, "platform", ipc.PlatformMock, "platform to report in HELLO (for tests of what the client shows per host OS: mock, linux-wayland, windows, macos)")
	flag.StringVar(&inputBlockedKey, "input-blocked-key", "", "each press of this KeyboardEvent.code toggles input_blocked (empty: never sent)")
	flag.StringVar(&captureClosedKey, "capture-closed-key", "", "each press of this KeyboardEvent.code sends capture_closed, as if screen sharing was stopped on the host (empty: never sent)")
	flag.StringVar(&holdCursorKey, "hold-cursor-key", "", "this KeyboardEvent.code ends the pretended host-side moves of the cursor on this connection (empty: never)")
	flag.BoolVar(&naturalScroll, "natural-scroll", true, "\"natural scrolling\" setting to report with scroll_pref")
	cursorFlag := flag.String("cursor", "client,embedded", "cursor drawing modes to report (the first is the initial mode; none means cursor_metadata is not declared)")
	flag.DurationVar(&cursorHostMove, "cursor-host-move", 3*time.Second, "interval at which the cursor pretends to move on the host side (0 disables)")
	flag.StringVar(&hostLayout, "host-layout", "", "host keyboard layout to report in HELLO (us, jp, another xkb name; empty reports none)")
	flag.BoolVar(&clipboardOn, "clipboard", true, "declare the clipboard capability (content received from the client becomes the mock host clipboard, in memory only)")
	flag.BoolVar(&clipboardFiles, "clipboard-files", true, "with -clipboard, also declare clipboard_files (false: text and images only)")
	flag.StringVar(&inputScene, "input-scene", "", "declare secure_input and report this input scene (normal, locked, password, unknown); in locked and password, text other than printable ASCII is refused with secure_input_refused")
	flag.StringVar(&passwordKey, "password-key", "", "with -input-scene normal, each press of this KeyboardEvent.code switches between the scenes normal and password (empty: never)")
	flag.BoolVar(&locksOut, "locks-out", false, "declare locks_out: the page warns that the computer locks itself after use")
	flag.BoolVar(&textFields, "text-fields", false, "declare text_field: a click in the left half of the screen goes to a text field, one in the right half leaves it (reported while the gateway asks for it)")
	flag.BoolVar(&soundOn, "sound", false, "declare sound and send a tone when the gateway asks for it")
	flag.BoolVar(&fitScreen, "fit-screen", false, "declare fit_screen (and capture_on_demand, which it goes with): the video gets the size that the client asks for")
	flag.BoolVar(&inputCounts, "input-counts", false, "declare input_counts and count keys and committed text")
	flag.BoolVar(&noFrames, "no-frames", false, "start screen sharing as usual but never send a video frame (the host's screen gives no picture; checks the client's notice)")
	flag.StringVar(&noPicture, "no-picture", "", "with -no-frames, tell the gateway why there is no picture (permission, display_off, failed; empty: not told)")
	flag.Parse()
	if noPicture != "" && (!noFrames || !ipc.IsNoPicture(noPicture)) {
		fmt.Fprintln(os.Stderr, "-no-picture must be permission, display_off or failed, and needs -no-frames")
		os.Exit(2)
	}
	if inputScene != "" && !ipc.IsScene(inputScene) {
		fmt.Fprintln(os.Stderr, "-input-scene must be normal, locked, password or unknown")
		os.Exit(2)
	}
	if passwordKey != "" && inputScene != ipc.SceneNormal {
		fmt.Fprintln(os.Stderr, "-password-key needs -input-scene normal")
		os.Exit(2)
	}
	if *cursorFlag != "none" {
		cursorModes = strings.Split(*cursorFlag, ",")
		if err := (&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: cursorModes[0], Modes: cursorModes}).Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "-cursor:", err)
			os.Exit(2)
		}
	}
	textMethods = strings.Split(*methods, ",")
	if err := (&ipc.Control{Kind: ipc.CtrlTextMethod, Method: textMethods[0], Methods: textMethods}).Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "-text-methods:", err)
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	if _, err := exec.LookPath(*ffmpeg); err != nil {
		log.Error("ffmpeg not found (see scripts/setup-ubuntu.sh)", "err", err)
		os.Exit(1)
	}
	params := VideoParams{Width: *width, Height: *height, FPS: *fps}
	if err := (&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: params.Width, Height: params.Height, FPS: params.FPS}).Validate(); err != nil {
		log.Error("invalid video parameters", "err", err)
		os.Exit(1)
	}

	l, err := ipc.Listen(*sock)
	if err != nil {
		log.Error("cannot open socket", "err", err)
		os.Exit(1)
	}
	log.Info("listening", "socket", *sock)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); l.Close() }()

	var busy atomic.Bool
	for {
		c, err := ipc.AcceptChecked(l)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Warn("connection rejected", "err", err)
			continue
		}
		if !busy.CompareAndSwap(false, true) {
			log.Warn("a gateway is already connected; closing the new connection")
			c.Close()
			continue
		}
		go func() {
			defer busy.Store(false)
			serve(ctx, c, *ffmpeg, params, log)
		}()
	}
}

func serve(ctx context.Context, nc net.Conn, ffmpeg string, params VideoParams, log *slog.Logger) {
	defer nc.Close()
	caps := []string{ipc.CapTextInput, ipc.CapInputEcho, ipc.CapTextMethodSelect}
	if cursorModes != nil {
		caps = append(caps, ipc.CapCursorMetadata)
	}
	if clipboardOn {
		caps = append(caps, ipc.CapClipboard)
		if clipboardFiles {
			caps = append(caps, ipc.CapClipboardFiles)
		}
	}
	if inputScene != "" {
		caps = append(caps, ipc.CapSecureInput)
	}
	if inputCounts {
		caps = append(caps, ipc.CapInputCounts)
	}
	if soundOn {
		caps = append(caps, ipc.CapSound)
	}
	if fitScreen {
		caps = append(caps, ipc.CapFitScreen, ipc.CapCaptureOnDemand)
	}
	if locksOut {
		caps = append(caps, ipc.CapLocksOut)
	}
	if textFields {
		caps = append(caps, ipc.CapTextField)
	}
	stopSound := func() {}
	defer func() { stopSound() }()
	hello := ipc.Hello{Role: ipc.RoleHelper, Platform: helloPlatform, Capabilities: caps}
	if hostLayout != "" {
		hello.HostLayout, hello.HostLayoutFrom = hostLayout, "mockhelper -host-layout"
	}
	c, err := ipc.Handshake(nc, hello, 3*time.Second)
	if err != nil {
		log.Error("handshake failed; disconnecting", "err", err)
		return
	}
	log.Info("gateway connected")
	defer log.Info("gateway connection closed")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sendInfo := func(p VideoParams) error {
		return c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: p.Width, Height: p.Height, FPS: p.FPS})
	}
	if err := sendInfo(params); err != nil {
		return
	}
	// Method for inserting committed text (the mock does not actually type anything; this is for checking the
	// switching round trip and the client display)
	textMethod := textMethods[0]
	sendTextMethod := func() error {
		return c.Send(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: textMethod, Methods: textMethods})
	}
	if err := sendTextMethod(); err != nil {
		return
	}
	if err := c.Send(&ipc.Control{Kind: ipc.CtrlScrollPref, Natural: &naturalScroll}); err != nil {
		return
	}
	if inputScene != "" {
		if err := c.Send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: inputScene}); err != nil {
			return
		}
	}
	if noPicture != "" && c.Remote().Has(ipc.CapNoPicture) {
		if err := c.Send(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: noPicture}); err != nil {
			return
		}
	}
	secure := inputScene == ipc.SceneLocked || inputScene == ipc.ScenePassword
	var counts ipc.InputCounts
	keyField := false                 // key_source: keys from the key-input field are not counted as keys
	inputBlocked := false             // -input-blocked-key
	watching, inField := false, false // -text-fields
	clip := newMockClip(c.Send)
	var cur *mockCursor
	if cursorModes != nil {
		cur = newMockCursor(c.Send, cursorModes, params.Width, params.Height)
		if err := cur.start(); err != nil {
			return
		}
		go cur.runHostMoves(ctx.Done(), cursorHostMove)
	}
	moved := func(x, y float32) {
		if cur != nil {
			cur.injected(x, y)
		}
	}

	var frameNo uint64
	var fpsMu sync.Mutex
	curFPS := params.FPS
	enc := NewEncoder(ffmpeg, params, log, func(au AccessUnit) error {
		if noFrames {
			return nil // as if the host's screen gave no picture (the client's "no picture" notice)
		}
		fpsMu.Lock()
		pts := frameNo * 1_000_000 / uint64(curFPS)
		frameNo++
		fpsMu.Unlock()
		return c.Send(&ipc.VideoFrame{PTSMicros: pts, Keyframe: au.Keyframe, Data: au.Data})
	})
	go func() {
		if err := enc.Run(ctx); err != nil {
			log.Warn("video output stopped", "err", err)
		}
		cancel()
		c.Close()
	}()

	echo := newEchoer(c)
	go echo.run(ctx)

	held := newHeldState()
	// When IPC is closed, release everything ourselves without waiting for release_all from the gateway
	defer func() {
		if s := held.releaseAll(); s != "" {
			log.Info("released all held input because IPC was closed", "released", s)
			fmt.Println("RELEASE_ALL (IPC closed) " + s)
		}
	}()

	for {
		m, err := c.Recv()
		if err != nil {
			if ctx.Err() == nil && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				log.Error("received an invalid message; disconnecting", "err", err)
			}
			return
		}
		switch v := m.(type) {
		case *ipc.Motion:
			moved(v.X, v.Y)
			if s, ok := echo.motion(v); ok {
				fmt.Println(s)
			}
		case *ipc.Button:
			moved(v.X, v.Y)
			held.button(v.Buttons)
			if in := v.X < 0.5; v.Buttons != 0 && watching && in != inField {
				inField = in
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlTextField, Active: &in})
			}
			s := fmt.Sprintf("BUTTON #%d x=%.3f y=%.3f buttons=%s", v.N, v.X, v.Y, describeButtons(v.Buttons))
			fmt.Println(s)
			echo.now(s)
		case *ipc.Wheel:
			moved(v.X, v.Y)
			s := fmt.Sprintf("WHEEL #%d x=%.3f y=%.3f delta=(%d,%d)", v.N, v.X, v.Y, v.DX, v.DY)
			fmt.Println(s)
			echo.now(s)
		case *ipc.ClipControl:
			if clipboardOn {
				clip.handle(v)
			}
		case *ipc.ClipData:
			if clipboardOn {
				clip.data(v)
			}
		case *ipc.Key:
			held.key(v.Code, v.Down)
			if passwordKey != "" && v.Code == passwordKey {
				if v.Down {
					secure = !secure
					sc := ipc.SceneNormal
					if secure {
						sc = ipc.ScenePassword
					}
					fmt.Println("INPUT_SCENE " + sc)
					_ = c.Send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: sc})
				}
				continue
			}
			if secure {
				// Like the real helper: nothing about input in a secure scene is shown
				if v.Down && counts.SecureInputSends == 0 {
					counts.SecureInputSends = 1
				}
				continue
			}
			if v.Down && !keyField {
				counts.Keys++
			}
			s := describeKey(v)
			fmt.Println(s)
			if v.Down && holdCursorKey != "" && v.Code == holdCursorKey && cur != nil {
				cur.hold() // before the echo: whoever sees it knows that no more moves are sent
			}
			echo.now(s)
			if v.Down && inputBlockedKey != "" && v.Code == inputBlockedKey {
				inputBlocked = !inputBlocked
				fmt.Printf("INPUT_BLOCKED %t\n", inputBlocked)
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(inputBlocked)})
			}
			if v.Down && captureClosedKey != "" && v.Code == captureClosedKey {
				fmt.Println("CAPTURE_CLOSED")
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
			}
		case *ipc.Text:
			if secure {
				if !printableASCII(v.Text) {
					fmt.Println("SECURE_INPUT_REFUSED")
					_ = c.Send(&ipc.Control{Kind: ipc.CtrlSecureInputRefused})
				} else if counts.SecureInputSends == 0 {
					counts.SecureInputSends = 1
				}
				continue
			}
			if textMethod == ipc.TextMethodClipboard {
				counts.TextClipboard++
				counts.TextClipboardChars += uint64(utf8.RuneCountInString(v.Text))
			} else {
				counts.TextIBus++
				counts.TextIBusChars += uint64(utf8.RuneCountInString(v.Text))
			}
			s := fmt.Sprintf("TEXT #%d %q method=%s", v.N, v.Text, textMethod)
			fmt.Println(s)
			echo.now(s)
			if imeReverted && textMethod == ipc.TextMethodIBus {
				fmt.Println("IME_REVERTED")
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlIMEReverted})
			}
			if textUndelivered {
				fmt.Println("TEXT_UNDELIVERED")
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlTextUndelivered})
			}
		case *ipc.Control:
			switch v.Kind {
			case ipc.CtrlInputCountsRequest:
				if inputCounts {
					cnt := counts
					counts = ipc.InputCounts{}
					_ = c.Send(&ipc.Control{Kind: ipc.CtrlInputCounts, Counts: &cnt})
				}
			case ipc.CtrlWatchField:
				watching = *v.Active
				log.Info("text field focus requested", "active", watching)
			case ipc.CtrlSetSound:
				stopSound()
				if *v.Active && soundOn {
					sctx, cancel := context.WithCancel(ctx)
					stopSound = cancel
					go sendTone(sctx, ffmpeg, log, func(f *ipc.AudioFrame) error { return c.Send(f) })
				}
				log.Info("sound requested", "active", *v.Active)
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlSoundState, Active: new(*v.Active && soundOn)})
			case ipc.CtrlKeySource:
				keyField = v.Source == ipc.KeySourceKeyField
			case ipc.CtrlHostLayout:
				log.Info("host layout received", "layout", v.Layout)
			case ipc.CtrlSetCursorMode:
				if cur != nil {
					mode := cur.setMode(v.Mode)
					log.Info("cursor mode change requested", "requested", v.Mode, "mode", mode)
					s := "CURSOR_MODE " + mode
					fmt.Println(s)
					echo.now(s)
				}
			case ipc.CtrlSetTextMethod:
				if slices.Contains(textMethods, v.Method) {
					textMethod = v.Method
				}
				log.Info("text method change requested", "requested", v.Method, "method", textMethod)
				fmt.Println("TEXT_METHOD " + textMethod)
				_ = sendTextMethod()
			case ipc.CtrlKeyframeRequest:
				log.Info("keyframe request received")
				enc.RequestKeyframe()
			case ipc.CtrlReleaseAll:
				released := held.releaseAll()
				log.Info("release_all received", "released", released)
				s := "RELEASE_ALL " + released
				fmt.Println(s)
				echo.now(s)
			case ipc.CtrlSetVideo, ipc.CtrlSetScreen:
				p := VideoParams{Width: v.Width, Height: v.Height, FPS: v.FPS}
				if v.Kind == ipc.CtrlSetScreen {
					if !fitScreen {
						continue
					}
					p.FPS = params.FPS
					if v.Width == 0 {
						p = params
					}
				}
				log.Info("video parameter change requested", "size", fmt.Sprintf("%dx%d", p.Width, p.Height), "fps", p.FPS)
				fpsMu.Lock()
				// Rescale so that pts stays monotonically increasing even when fps changes
				frameNo = frameNo * uint64(p.FPS) / uint64(curFPS)
				curFPS = p.FPS
				fpsMu.Unlock()
				enc.SetParams(p)
				_ = sendInfo(p)
				if cur != nil {
					cur.setSize(p.Width, p.Height)
				}
			}
		}
	}
}

// printableASCII reports whether s has only printable ASCII, newline and tab (what the mock pretends it can type in
// a secure scene).
func printableASCII(s string) bool {
	for _, r := range s {
		if (r < 0x20 && r != '\n' && r != '\t') || r > 0x7e {
			return false
		}
	}
	return true
}

// ---- Input display and echo ----

func describeButtons(b uint8) string {
	names := []string{"left", "right", "middle", "back", "forward"}
	var out []string
	for i, n := range names {
		if b&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return "[" + strings.Join(out, ",") + "]"
}

func describeMods(m uint8) string {
	names := []string{"shift", "ctrl", "alt", "meta", "capslock"}
	var out []string
	for i, n := range names {
		if m&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return "[" + strings.Join(out, ",") + "]"
}

func describeKey(k *ipc.Key) string {
	dir := "up"
	if k.Down {
		dir = "down"
	}
	return fmt.Sprintf("KEY %s %s mods=%s #%d", k.Code, dir, describeMods(k.Mods), k.N)
}

// heldState is the set of held keys and buttons (for the real helper, those injected and not yet released).
type heldState struct {
	mu      sync.Mutex
	keys    map[string]bool
	buttons uint8
}

func newHeldState() *heldState { return &heldState{keys: map[string]bool{}} }

func (h *heldState) key(code string, down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if down {
		h.keys[code] = true
	} else {
		delete(h.keys, code)
	}
}

func (h *heldState) button(b uint8) {
	h.mu.Lock()
	h.buttons = b
	h.mu.Unlock()
}

// releaseAll marks everything held as released and returns what it was (or "keys=[] buttons=[]" if nothing).
// The real helper injects the release of each key and button at this point.
func (h *heldState) releaseAll() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.keys))
	for k := range h.keys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	s := fmt.Sprintf("keys=[%s] buttons=%s", strings.Join(keys, ","), describeButtons(h.buttons))
	clear(h.keys)
	h.buttons = 0
	return s
}

// echoer returns a summary of received input to the gateway with input_echo.
// Pointer motion is sent only as the latest one every 100ms; everything else immediately.
type echoer struct {
	c *ipc.Conn

	mu        sync.Mutex
	lastPrint time.Time
	pending   string
}

func newEchoer(c *ipc.Conn) *echoer { return &echoer{c: c} }

// motion records a summary of the pointer motion and returns (string, true) if it should be printed to standard
// output (at most once every 200ms). The echo sends only the latest one every 100ms.
func (e *echoer) motion(p *ipc.Motion) (string, bool) {
	s := fmt.Sprintf("MOTION x=%.3f y=%.3f", p.X, p.Y)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending = s
	if time.Since(e.lastPrint) > 200*time.Millisecond {
		e.lastPrint = time.Now()
		return s, true
	}
	return "", false
}

func (e *echoer) now(s string) {
	e.mu.Lock()
	e.pending = ""
	e.mu.Unlock()
	e.send(s)
}

func (e *echoer) send(s string) {
	if len(s) > ipc.MaxEchoLen {
		s = s[:ipc.MaxEchoLen]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	_ = e.c.Send(&ipc.Control{Kind: ipc.CtrlInputEcho, Text: s})
}

func (e *echoer) run(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.mu.Lock()
			s := e.pending
			e.pending = ""
			e.mu.Unlock()
			if s != "" {
				e.send(s)
			}
		}
	}
}
