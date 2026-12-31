// helper-linux is the helper for Linux (GNOME on Wayland) (IPC v1).
//
// It is built as a component that runs inside a GNOME session and does not depend on which session (the normal desktop
// or a headless one) it runs in. The screen is captured either from a physical monitor (the seat0 desktop; for
// development and testing) or from a virtual monitor (the phase 2b headless session: there is no physical monitor, so
// Mutter is asked to create a virtual monitor only while the screen is shared). The default (-capture auto) decides by
// whether a physical monitor exists.
// In phase 2a it is started by hand. Even when started from outside the desktop session (for example over SSH), it
// connects to the same user's session bus (DBUS_SESSION_BUS_ADDRESS, default /run/user/<UID>/bus) and works.
//
// It declares capture_on_demand in HELLO, and only between capture_start from the gateway and capture_stop (or a
// disconnect), that is, while a client is connected, it creates a Mutter session, sends the screen as H.264 and injects
// input. While the screen is shared, GNOME shows an indicator in the top bar (docs/ARCHITECTURE.md).
// Committed text is delivered with CommitText through an IBus input engine (y2-remote-commit). The IBus connection that
// registered the engine is kept while helper-linux runs; the IBus global engine is switched only while the screen is
// shared and restored afterwards.
// A client operation (CONTROL set_text_method) can switch to the clipboard method for the rest of that session.
// If IBus is not available, only the clipboard method is used.
//
// If the session is closed from outside (for example with the stop button in the top bar, or Mutter removing the
// virtual monitor), only that screen sharing period ends: the helper sends CONTROL capture_closed (external), keeps
// the gateway connection and keeps running, and the next capture_start creates a new session (capability
// capture_recreate, added 2026-12-19). If sessions are closed from outside externalCloseLimit times within
// externalCloseWindow, capture_start is refused (capture_closed repeated) until externalCloseWindow has passed since
// the last close, so that a session is not created and closed again without end.
//
// Clipboard sharing (docs/CLIPBOARD.md, capability clipboard): text, PNG images and files in both directions through
// the Mutter session clipboard; files from the client are saved in ~/Downloads/y2-remote.
//
// Secure input (docs/SECURE-INPUT.md, capabilities secure_input and input_counts): on the lock screen and in password
// fields, committed text is typed as keystrokes on the host's layout, the clipboard is not used, and nothing about
// the input is logged or counted except the number of secure scenes with input.
//
// Cursor (-cursor; decided 2026-12-15, docs/ARCHITECTURE.md): with auto (the default), if y2-capture (capture/; in the
// same directory as helper-linux, or -capture-bin) is usable, the cursor is not drawn into the video (Mutter's
// cursor-mode=metadata) and y2-capture reads the video plus the cursor shape and position. If it is not usable, or
// becomes unusable later (it ends before the first frame, or crashes several times in a short time), the helper falls
// back to drawing the cursor into the video (cursor-mode=embedded with gst-launch-1.0). When falling back mid-way, it
// closes the connection to the gateway, and the gateway's reconnect (which sends capture_start again) recreates the
// session in the embedded mode.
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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/clipboard"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keylayout"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
	"github.com/jyz002xyz/y2-remote/ipc/crashloop"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

// Limits for recreating the screen sharing session after it was closed from outside: after externalCloseLimit closes
// within externalCloseWindow, capture_start is refused until externalCloseWindow has passed since the last close.
const (
	externalCloseLimit  = 3
	externalCloseWindow = 5 * time.Minute
)

func main() {
	defSock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError) // a mistake in the arguments goes through fail, too
	sock := flag.String("socket", defSock, "IPC socket to listen on")
	endRun, crashed := crashloop.Begin("helper")
	fail := func(code int) {
		endRun()
		socks := []string{*sock, defSock}
		if v, ok := conffile.Explicit(os.Args[1:], "socket"); ok { // the arguments may not have been parsed yet
			socks = append(socks, v)
		}
		socks = append(socks, conffile.Peek("helper", os.Args[1:], "socket")...) // nor the configuration files read
		lockInstead(slog.New(slog.NewTextHandler(os.Stderr, nil)), scene.Desk{}, filepath.Dir(defSock), socks...)
		os.Exit(code)
	}
	if conffile.OldUnit() { // first, so that it is there however the start ends
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Warn(conffile.OldUnitNotice)
	}
	if conffile.SandboxOff() {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Warn(conffile.SandboxOffNotice)
	}
	capture := flag.String("capture", mutter.CaptureAuto, "screen capture method: auto (virtual monitor if there is no physical monitor, i.e. in a headless session; otherwise the physical monitor) / monitor / virtual")
	monitor := flag.String("monitor", "", "connector name used for physical monitor capture (e.g. eDP-1, HDMI-1); empty means the primary monitor")
	virtualSize := flag.String("virtual-size", defaultVirtualSize, "size of the virtual monitor (WIDTHxHEIGHT, scale 1); the refresh rate is -fps")
	fps := flag.Int("fps", 30, "video fps (the GOP is the same value, i.e. 1 second)")
	bitrate := flag.Int("bitrate", 4000, "target bitrate of x264enc (kbps); not used with VA-API (CQP)")
	maxWidth := flag.Int("max-width", 0, "if greater than 0, widths above this are scaled down (keeping the aspect ratio)")
	encoder := flag.String("encoder", video.Auto, "auto (VA-API if usable, otherwise x264enc) / va / x264")
	textMethod := flag.String("text-method", "auto", "input method for committed text: auto (IBus if usable, otherwise the clipboard) / ibus / clipboard")
	pasteSpec := flag.String("paste-keys", "ctrl+v", "keys used to paste in the fallback (clipboard) method (e.g. ctrl+v, ctrl+shift+v, shift+insert)")
	gst := flag.String("gst", "gst-launch-1.0", "gst-launch-1.0 executable")
	cursorMode := flag.String("cursor", cursorAuto, "cursor handling: auto (if y2-capture is usable, receive it as metadata and draw it on the client; otherwise draw it into the video) / embedded (draw it into the video)")
	captureBin := flag.String("capture-bin", "", "y2-capture executable (empty means y2-capture in the same directory as helper-linux)")
	sound := flag.Bool("sound", true, "send what this computer plays when a device asks for it; false refuses it whatever the gateway says")
	lockAfter := flag.String("lock-after-use", lockOff, "lock a headless session a minute after the last device has left: off / headless (it can be unlocked from a device; the desktop in front of the machine is never locked)")
	debug := flag.Bool("debug", false, "write debug logs (input type and code; never the content of TEXT)")
	flag.String(conffile.FlagName, "", "config file (if given, only that file is read; none reads no file; default "+strings.Join(conffile.Paths("helper"), " and ")+")")
	if crashed != nil {
		fmt.Fprintln(os.Stderr, "not starting the helper again:", crashed)
		fail(conffile.ExitCode)
	}
	confFiles, err := conffile.Load(flag.CommandLine, "helper", os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "refusing to start:", err)
		fail(conffile.ExitCode)
	}
	if err := flag.CommandLine.Parse(os.Args[1:]); errors.Is(err, flag.ErrHelp) {
		endRun()
		os.Exit(0)
	} else if err != nil {
		fail(conffile.ExitCode)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	log.Info("config files", "files", confFiles)
	for _, w := range conffile.DirWarnings(confFiles) {
		log.Warn("config file directory is not private", "detail", w)
	}

	paste, err := inject.PasteKeys(*pasteSpec)
	if err != nil {
		log.Error("invalid paste keys", "err", err)
		fail(conffile.ExitCode)
	}
	if *fps < 1 || *fps > 60 {
		log.Error("fps must be between 1 and 60", "fps", *fps)
		fail(conffile.ExitCode)
	}
	vw, vh, err := parseSize(*virtualSize)
	if err != nil {
		log.Error("invalid -virtual-size", "err", err)
		fail(conffile.ExitCode)
	}
	switch *capture {
	case mutter.CaptureAuto, mutter.CaptureMonitor, mutter.CaptureVirtual:
	default:
		log.Error("-capture must be auto, monitor or virtual", "capture", *capture)
		fail(conffile.ExitCode)
	}
	switch *encoder {
	case video.Auto, video.VA, video.X264:
	default:
		log.Error("-encoder must be auto, va or x264", "encoder", *encoder)
		fail(conffile.ExitCode)
	}
	switch *textMethod {
	case "auto", "ibus", "clipboard":
	default:
		log.Error("-text-method must be auto, ibus or clipboard", "text_method", *textMethod)
		fail(conffile.ExitCode)
	}
	switch *lockAfter {
	case lockOff, lockHeadless:
	case lockAny:
		log.Error("-lock-after-use any is not in this version: locking the desktop in front of the machine is not reliable enough yet. Use headless (locks only a headless session) or off", "lock_after_use", *lockAfter)
		fail(conffile.ExitCode)
	default:
		log.Error("-lock-after-use must be off or headless", "lock_after_use", *lockAfter)
		fail(conffile.ExitCode)
	}
	if _, err := exec.LookPath(*gst); err != nil {
		log.Error("gst-launch-1.0 not found (see scripts/setup-helper-linux.sh)", "err", err)
		fail(1)
	}
	if *cursorMode != cursorAuto && *cursorMode != cursorEmbedded {
		log.Error("-cursor must be auto or embedded", "cursor", *cursorMode)
		fail(conffile.ExitCode)
	}
	capPath := ""
	if *cursorMode == cursorAuto {
		capPath = findCapture(*captureBin, log)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		log.Error("cannot determine the home directory (needed for files received from the client)", "err", err)
		fail(1)
	}
	h := &helper{
		log: log,
		opener: &mutter.Opener{Capture: *capture, Monitor: *monitor, Log: log,
			VirtualWidth: vw, VirtualHeight: vh, VirtualRefresh: float64(*fps)},
		enc: &video.Encoder{Gst: *gst, Capture: capPath, Choice: *encoder, Log: log,
			Params: video.Params{FPS: *fps, BitrateKbps: *bitrate, MaxWidth: *maxWidth}},
		after:       afterUse{mode: *lockAfter, desk: scene.Desk{}, sock: absPath(*sock), note: lockNote(filepath.Dir(defSock), *sock)},
		canSound:    soundUsable(*sound, capPath),
		paste:       paste,
		textMethod:  *textMethod,
		downloadDir: filepath.Join(home, "Downloads", "y2-remote"),
	}
	if *textMethod != "clipboard" {
		state, err := ibus.StatePath()
		if err != nil {
			log.Error("cannot determine where to record the IBus engine", "err", err)
			fail(1)
		}
		h.keeper = newKeeper(state, log)
		// If a previous abnormal exit failed to restore the IBus engine, restore it with a non-registering connection
		if err := h.keeper.Recover(); err != nil {
			log.Warn("cannot check the IBus engine record from the previous run", "err", err)
		}
		// Register the engine and keep it registered until exit (on failure, try again when screen sharing starts)
		if err := h.keeper.Open(); err != nil {
			log.Warn("cannot register the engine with IBus (will retry when screen sharing starts)", "err", err)
		}
	}

	l, err := ipc.Listen(*sock)
	if err != nil {
		log.Error("cannot open the socket", "err", err)
		fail(1)
	}
	log.Info("listening", "socket", *sock, "backend", h.opener.Name(), "encoder", *encoder,
		"capture", *capture, "cursor", orDefault(capPath, "embedded"), "monitor", orDefault(*monitor, "primary"), "virtual_size", fmt.Sprintf("%dx%d", vw, vh), "text_method", *textMethod, "dbus", os.Getenv("DBUS_SESSION_BUS_ADDRESS"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); l.Close() }()
	h.lockOwed()

	var busy atomic.Bool
	for {
		c, err := ipc.AcceptChecked(l)
		if err != nil {
			if ctx.Err() != nil {
				break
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
			h.serve(ctx, c)
		}()
	}
	// Wait for serve's cleanup (release everything and stop the session) to finish. Stopping the encoder alone may take
	// 5 seconds. If it takes longer than this, lockAtExit locks all the same
	for i := 0; i < 200 && busy.Load(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	h.lockAtExit()
	if h.keeper != nil {
		// Close the registering connection. Closing it unsets the global engine, so check and set it again with a
		// non-registering connection
		if err := h.keeper.Close(); err != nil {
			log.Warn("could not restore the IBus engine; please select the input source again", "err", err)
		}
	}
	log.Info("exited")
	endRun()
}

// defaultVirtualSize is the default size of the virtual monitor, chosen as follows:
// 1280x720 (16:9, scale 1) makes GNOME's standard text readable on an iPhone in landscape and keeps the x264 load low.
const defaultVirtualSize = "1280x720"

// parseSize reads "WIDTHxHEIGHT". Width and height must be even, from 320x240 to 3840x2160.
func parseSize(v string) (int, int, error) {
	var w, h int
	if n, err := fmt.Sscanf(v, "%dx%d", &w, &h); err != nil || n != 2 || fmt.Sprintf("%dx%d", w, h) != v {
		return 0, 0, fmt.Errorf("use the form WIDTHxHEIGHT (e.g. 1280x720): %q", v)
	}
	if w < 320 || h < 240 || w > 3840 || h > 2160 || w%2 != 0 || h%2 != 0 {
		return 0, 0, fmt.Errorf("size must be even and between 320x240 and 3840x2160: %q", v)
	}
	return w, h, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// Values of -cursor
const (
	cursorAuto     = "auto"
	cursorEmbedded = "embedded"
)

// findCapture looks for y2-capture and returns its path if --check (whether the required GStreamer elements exist)
// passes. Returns an empty string if it is not usable.
func findCapture(flagPath string, log *slog.Logger) string {
	p := flagPath
	if p == "" {
		exe, err := os.Executable()
		if err != nil {
			log.Warn("cannot locate y2-capture; drawing the cursor into the video", "err", err)
			return ""
		}
		p = filepath.Join(filepath.Dir(exe), "y2-capture")
	}
	if _, err := os.Stat(p); err != nil {
		log.Warn("y2-capture not found; drawing the cursor into the video (build it with make install in capture/, or scripts/install-user-units.sh)", "path", p)
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, p, "--check").CombinedOutput(); err != nil {
		log.Warn("y2-capture is not usable; drawing the cursor into the video", "path", p, "err", err, "out", strings.TrimSpace(string(out)))
		return ""
	}
	return p
}

type helper struct {
	log           *slog.Logger
	opener        backend.Opener
	captureBroken atomic.Bool // y2-capture became unusable (later sessions draw the cursor into the video)
	noFit         atomic.Bool // y2-capture gave no video at a size that the client chose (fit.go)
	enc           *video.Encoder
	paste         []uint32
	textMethod    string       // -text-method
	keeper        *ibus.Keeper // connection that registered the IBus engine (nil with -text-method clipboard)
	downloadDir   string       // where files from the client are saved (D14: ~/Downloads/y2-remote)

	// Replaceable for tests (nil means the real implementation)
	openLock   func() scene.LockSource                                                                                // lock state source (D-Bus)
	runVideo   func(ctx context.Context, st backend.Stream, info func(video.Info), out func(video.Frame) error) error // encoder
	scrollPref func() (natural bool, err error)                                                                       // host scroll setting
	readLayout keylayout.Reader                                                                                       // host input sources
	runSound   func(ctx context.Context, out func(pts uint64, packet []byte) error) error                             // sound.go
	now        func() time.Time
	displayOff func(ctx context.Context) (bool, error) // nopicture.go

	noPictureEvery time.Duration // for tests (0: the constant of the same name)

	canSound bool // y2-capture can record the host's sound

	after afterUse // lockafter.go

	// closedUntold: sharing was stopped on the host, but the connection ended before the gateway was told. The next
	// capture_start is answered with capture_closed. Used only by serve, which runs once at a time
	closedUntold bool

	cmu    sync.Mutex
	closes []time.Time // recent external closes (within externalCloseWindow)
	until  time.Time   // capture_start is refused until then (after too many external closes)
}

func (h *helper) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// recordExternalClose records that the session was closed from outside and reports whether that reached the limit
// (capture_start is then refused for externalCloseWindow).
func (h *helper) recordExternalClose() (limited bool, closes int) {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	now := h.clock()
	kept := h.closes[:0]
	for _, t := range h.closes {
		if now.Sub(t) < externalCloseWindow {
			kept = append(kept, t)
		}
	}
	h.closes = append(kept, now)
	if len(h.closes) >= externalCloseLimit {
		closes = len(h.closes)
		h.until = now.Add(externalCloseWindow)
		h.closes = nil
		return true, closes
	}
	return false, len(h.closes)
}

// recreateBlocked reports whether capture_start is refused because of repeated external closes.
func (h *helper) recreateBlocked() bool {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	return h.clock().Before(h.until)
}

func newKeeper(state string, log *slog.Logger) *ibus.Keeper {
	return &ibus.Keeper{
		Connect: func(onChanged func(string)) (ibus.Registered, error) {
			addr, err := ibus.Address()
			if err != nil {
				return nil, err
			}
			return ibus.Connect(addr, onChanged)
		},
		Dial: func() (ibus.Plain, error) {
			addr, err := ibus.Address()
			if err != nil {
				return nil, err
			}
			return ibus.Dial(addr)
		},
		State:          state,
		Log:            log,
		EnsureTries:    5,
		EnsureInterval: 200 * time.Millisecond,
		FocusWait:      300 * time.Millisecond,
	}
}

// capture is one screen sharing period (from capture_start to capture_stop).
type capture struct {
	sess    backend.Session
	in      *inject.Injector
	cancel  context.CancelFunc
	encDone chan struct{}
	ibusOn  bool // the IBus global engine was switched (restored with Keeper.Stop at the end)

	// How committed text is entered (ipc.TextMethod*). method is the current method of this session; methods are the
	// usable ones
	method    string
	methods   []string
	committer inject.TextCommitter // destination used by the IBus method

	sound        *soundRun          // recording of the host's sound (nil: never asked for)
	clip         *clipshare.Manager // clipboard sharing
	scene        *scene.Tracker     // secure input scene
	securePeriod uint64             // last scene period counted in secure_input_sends
	focusMoved   time.Time          // when a click, Tab or Enter was injected last (ibus.Committer.ToPassword)
	fieldOn      bool               // the gateway wants to know the focus (watchField)
	fieldLook    <-chan time.Time   // when to look for it again
	passwordRun  bool               // no text for an ordinary field came since text for a password field was counted

	// Host cursor (cursor_metadata). cursorModes are the drawing modes usable in this session (ipc.CursorMode*)
	cursorModes []string
	moves       cursor.HostMoves // positions of injected pointer events (to decide whether the host moved the cursor)
	cmu         sync.Mutex       // guards the fields below
	cursorMode  string           // current drawing mode
	fw, fh      int              // original video size reported by y2-capture
	badShapes   map[uint32]bool  // shapes that could not be turned into IPC messages (states with them are sent as "hidden")
}

// onCursor turns a y2-capture cursor message into an IPC message and sends it to the gateway (called from the
// encoder goroutine).
func (cp *capture) onCursor(c *ipc.Conn, log *slog.Logger, ev cursor.Event) {
	cp.cmu.Lock()
	defer cp.cmu.Unlock()
	switch v := ev.(type) {
	case cursor.Format:
		cp.fw, cp.fh = v.Width, v.Height
	case cursor.Shape:
		s, err := cursor.ToIPC(v, cp.fw, cp.fh)
		if err != nil {
			if !cp.badShapes[v.ID] && len(cp.badShapes) < 1024 {
				log.Warn("cannot send the cursor shape (the cursor is hidden while this shape is used)", "id", v.ID, "size", fmt.Sprintf("%dx%d", v.Width, v.Height), "err", err)
				cp.badShapes[v.ID] = true
			}
			return
		}
		delete(cp.badShapes, v.ID)
		if err := c.Send(s); err != nil {
			log.Debug("cannot send the cursor shape", "err", err)
		}
	case cursor.State:
		if cp.cursorMode != ipc.CursorModeClient {
			return // no states while the cursor is overlaid on the video ("hidden" was sent when switching)
		}
		if cp.badShapes[v.ShapeID] {
			v.Visible, v.ShapeID = false, 0
		}
		moved := v.Visible && cp.moves.Moved(v.X, v.Y, cp.fw, cp.fh)
		if err := c.Send(cursor.StateToIPC(v, cp.fw, cp.fh, moved)); err != nil {
			log.Debug("cannot send the cursor state", "err", err)
		}
	}
}

// link is the state of one gateway connection (used only by the serve goroutine).
type link struct {
	c        *ipc.Conn
	send     func(ipc.Message) error // c.Send (replaceable in tests)
	layout   string                  // host_layout from the gateway ("" until received)
	detected string                  // layout found in the GNOME input sources ("" if unknown)
	policy   *ipc.ClipPolicy         // effective clipboard policy from the gateway (nil until received)
	counts   ipc.InputCounts         // since the previous input_counts_request
	keyField bool                    // key_source: the following KEY messages come from the key-input field (never counted)
	// undeliveredAt is when text_undelivered was last sent (at most one per second)
	undeliveredAt time.Time
}

// keyUnknown is evdev's KEY_UNKNOWN, which no keyboard layout gives a meaning.
const keyUnknown = 240

// addDevices makes Mutter add its virtual keyboard and pointer before the user types or taps. A headless session has no
// others, and when the first key adds the keyboard, the focused window loses the focus for a moment: the first letter was
// usually lost (measured 2026-12-26, GNOME 50 with Chrome). When the first tap adds the pointer, it is over before the
// applications have taken notice of the pointer, and was always lost (measured 2026-12-28, GNOME 50 with GTK 4; a mouse
// moves before it clicks). A scroll by nothing adds it. Not on a desktop with a real screen, which a key would wake up.
func (h *helper) addDevices(sess backend.Session) {
	if st := sess.Stream(); !st.Virtual && !strings.HasPrefix(st.Name, "Meta-") { // Meta-N: Mutter's virtual monitors
		return
	}
	if err := errors.Join(sess.Key(keyUnknown, true), sess.Key(keyUnknown, false)); err != nil {
		h.log.Warn("cannot prepare the virtual keyboard; the first key may be lost", "err", err)
	}
	if err := sess.AxisSmooth(0, 0); err != nil {
		h.log.Warn("cannot prepare the virtual pointer; the first tap may be lost", "err", err)
	}
}

// startCapture starts screen sharing: the Mutter session, the encoder, the IBus engine, clipboard sharing and the
// secure input scene. When the session is closed from outside, sess.Done is closed (handled by serve).
func (h *helper) startCapture(ctx context.Context, l *link) (*capture, error) {
	c := l.c
	if mo, ok := h.opener.(*mutter.Opener); ok {
		mo.CursorMode = mutter.CursorEmbedded
		if h.enc.Capture != "" && !h.captureBroken.Load() {
			mo.CursorMode = mutter.CursorMetadata
		}
	}
	sess, err := h.opener.Open(ctx)
	if err != nil {
		return nil, err
	}
	st := sess.Stream()
	h.log.Info("screen sharing session started (GNOME shows an indicator in the top bar)",
		"monitor", st.Name, "virtual", st.Virtual, "size", fmt.Sprintf("%dx%d", st.Width, st.Height),
		"pointer", fmt.Sprintf("%.0fx%.0f", st.PointerWidth, st.PointerHeight), "node", st.Node, "cursor_metadata", st.CursorMetadata)
	h.addDevices(sess)
	cp := &capture{sess: sess, in: inject.New(sess, h.log, h.paste), encDone: make(chan struct{}), badShapes: map[uint32]bool{}}
	h.setupText(cp)
	if cm, ok := cp.committer.(*ibus.Committer); ok {
		// Tell the client, through the gateway, that the host input source was changed from outside and was restored
		// (added 2026-12-19)
		cm.OnReassert = func() {
			if err := c.Send(&ipc.Control{Kind: ipc.CtrlIMEReverted}); err != nil {
				h.log.Debug("cannot send ime_reverted", "err", err)
			}
		}
	}
	// On the y2-capture path, start with client-side drawing (client) and allow switching to overlaying on the video
	// (embedded) without dropping the connection. On the path where Mutter draws into the video (y2-capture not
	// usable), only embedded is available
	cp.cursorMode, cp.cursorModes = ipc.CursorModeEmbedded, []string{ipc.CursorModeEmbedded}
	if st.CursorMetadata {
		cp.cursorMode, cp.cursorModes = ipc.CursorModeClient, []string{ipc.CursorModeClient, ipc.CursorModeEmbedded}
		h.enc.SetEmbed(false)
	}
	h.enc.OnCursor = func(ev cursor.Event) { cp.onCursor(c, h.log, ev) }

	h.startClipboard(cp, l)

	cctx, cancel := context.WithCancel(ctx)
	cp.cancel = cancel
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				cp.clip.Tick()
			}
		}
	}()
	if st.Resizable {
		h.enc.Resize(st.Width, st.Height)
	}
	run := h.runVideo
	if run == nil {
		run = h.enc.Run
	}
	var seen atomic.Bool // a video frame came
	go h.watchFirstFrame(cctx, c, st, &seen)
	go func() {
		defer close(cp.encDone)
		// Until the first picture of a new size, the monitor has the old one, and so have the clicks
		var sized *video.Info
		err := run(cctx, st, func(i video.Info) {
			sized = &i
			h.log.Info("video parameters", "encoder", i.Encoder, "size", fmt.Sprintf("%dx%d", i.Width, i.Height), "fps", i.FPS)
			_ = c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: i.Width, Height: i.Height, FPS: i.FPS, Encoder: i.Encoder})
		}, func(f video.Frame) error {
			seen.Store(true)
			if sized != nil {
				noteSize(sess, *sized)
				sized = nil
			}
			return c.Send(&ipc.VideoFrame{PTSMicros: f.PTSMicro, Keyframe: f.Keyframe, Data: f.Data})
		})
		if err != nil && cctx.Err() == nil {
			if errors.Is(err, video.ErrCaptureBroken) && st.Resizable {
				// Try the usual size before giving up y2-capture: the next connection does not declare fit_screen
				h.noFit.Store(true)
				h.log.Warn("no video at the size that the client chose; back to the usual size until the helper is restarted; closing the connection to recreate the session", "err", err)
			} else if errors.Is(err, video.ErrCaptureBroken) {
				// From now on draw the cursor into the video (the gateway's reconnect recreates the session in that mode)
				h.captureBroken.Store(true)
				h.log.Warn("y2-capture is not usable; falling back to drawing the cursor into the video; closing the connection to recreate the session", "err", err)
			} else {
				// Do not continue while video cannot be sent. Close the connection and start again on the gateway's
				// reconnect (which sends capture_start again)
				h.log.Warn("video output stopped; closing the connection", "err", err)
				h.sendNoPicture(c, ipc.NoPictureFailed)
			}
			c.Close()
		}
	}()
	return cp, nil
}

func (h *helper) lockSource() scene.LockSource {
	if h.openLock != nil {
		return h.openLock()
	}
	return scene.OpenDBusLock()
}

// lockScene reads the scene once, without a capture (then no password field is watched).
func (h *helper) lockScene(ctx context.Context) string {
	src := h.lockSource()
	defer src.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return scene.Decide(src.Read(ctx), false)
}

// How long, and how often, the lock state is read after the session was closed from outside (reportLock)
const (
	lockWatchTime  = 3 * time.Second
	lockWatchEvery = 200 * time.Millisecond
)

// reportLock tells the client that the screen was locked, if it is within lockWatchTime after the session was closed
// from outside. GNOME closes the session first and says that the screen is locked only when the lock screen has slid in
// (0.3 s or more later), so at the time of closing a lock looks the same as the stop button. For the same reason this
// only changes what the client says: sharing stays stopped in both cases, because someone may press the stop button and
// then lock the screen. The returned function ends the watch and waits for it.
func (h *helper) reportLock(ctx context.Context, l *link) (stop func()) {
	ctx, cancel := context.WithTimeout(ctx, lockWatchTime)
	done := make(chan struct{})
	go func() {
		defer close(done)
		src := h.lockSource()
		defer src.Close()
		for {
			if src.Read(ctx) == scene.Locked && ctx.Err() == nil {
				// Not logged, as in startClipboard
				if err := l.send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: ipc.SceneLocked}); err != nil {
					h.log.Debug("cannot send input_scene", "err", err)
				}
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(lockWatchEvery):
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// startClipboard starts clipboard sharing and the secure input scene for a capture. The scene is reported to the
// gateway (input_scene) at once and on every change; clipboard sharing is paused in secure scenes.
func (h *helper) startClipboard(cp *capture, l *link) {
	cp.clip = clipboard.NewManager(cp.sess, l.send, h.downloadDir, h.log)
	if l.policy != nil {
		cp.clip.SetPolicy(l.policy)
	}
	cp.sess.WatchClipboard(cp.clip.OwnerChanged)
	// Nothing about scene changes is logged (only sent to the gateway)
	cp.scene = scene.NewTracker(h.lockSource(), false, func(s string) {
		cp.clip.SetScene(s != ipc.SceneNormal, s == ipc.SceneLocked || s == ipc.SceneUnknown)
		if err := l.send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: s}); err != nil {
			h.log.Debug("cannot send input_scene", "err", err)
		}
	})
	if h.keeper != nil {
		h.keeper.WatchPassword(cp.scene.SetPassword) // reports the present state too, in order with later changes
	}
}

// setupText decides how committed text is entered. The default is the IBus method. If IBus is not usable, only the
// clipboard method is used.
func (h *helper) setupText(cp *capture) {
	if h.keeper == nil {
		h.log.Info("committed text is entered through the clipboard (-text-method clipboard; the clipboard content is overwritten)")
		cp.methods = []string{ipc.TextMethodClipboard}
		cp.method = ipc.TextMethodClipboard
		return
	}
	committer, err := h.keeper.Start()
	switch {
	case err == nil:
		cp.ibusOn = true
		cp.committer = committer
		cp.methods = []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}
		if h.textMethod == "ibus" {
			cp.methods = []string{ipc.TextMethodIBus} // do not use the clipboard
		}
	case h.textMethod == "ibus":
		h.log.Error("cannot use the IBus engine; committed text will not be entered (-text-method ibus)", "err", err)
		cp.committer = failCommitter{err}
		cp.methods = []string{ipc.TextMethodIBus}
	default:
		h.log.Warn("cannot use the IBus engine; committed text is entered only with the clipboard method (the content is overwritten)", "err", err)
		cp.methods = []string{ipc.TextMethodClipboard}
	}
	h.setTextMethod(cp, cp.methods[0])
}

// setTextMethod sets how committed text is entered in this session to method (unchanged if method is not usable).
func (h *helper) setTextMethod(cp *capture, method string) {
	if !slices.Contains(cp.methods, method) {
		// In a new session the gateway asks for the default (ibus), so this path is taken every time where IBus is
		// not usable
		h.log.Info("requested text input method is not usable; keeping the current one", "requested", method, "method", cp.method, "methods", cp.methods)
		return
	}
	cp.method = method
	if method == ipc.TextMethodIBus {
		cp.in.SetTextCommitter(cp.committer)
		h.log.Info("text input method: IBus (the clipboard is not used)")
		h.clearClipboard(cp, "switched back to IBus", false)
		return
	}
	cp.in.SetTextCommitter(nil)
	h.log.Warn("text input method: clipboard (the clipboard content is overwritten on every paste)")
}

// sendTextMethod tells the gateway the current text input method and the usable methods.
func sendTextMethod(c *ipc.Conn, cp *capture) {
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: cp.method, Methods: cp.methods})
}

// sendScrollPref tells the gateway the host touchpad's "natural scrolling" setting (scroll_pref).
// The client matches the two-finger scroll direction to it, because the host's "natural scrolling" setting appears not
// to apply to scrolling injected with Mutter's NotifyPointerAxis (it is a libinput setting that only applies to
// physical devices).
// If it cannot be read, nothing is sent (the client uses its default direction)
func (h *helper) sendScrollPref(c *ipc.Conn) {
	read := h.scrollPref
	if read == nil {
		read = gsettingsNaturalScroll
	}
	natural, err := read()
	if err != nil {
		h.log.Warn("cannot read the host scroll direction setting (the client uses its default direction)", "err", err)
		return
	}
	h.log.Info("host scroll direction (touchpad natural scrolling)", "natural", natural)
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlScrollPref, Natural: &natural})
}

// gsettingsNaturalScroll reads the touchpad's natural-scroll setting with gsettings.
func gsettingsNaturalScroll() (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gsettings", "get", "org.gnome.desktop.peripherals.touchpad", "natural-scroll").Output()
	v := strings.TrimSpace(string(out))
	if err != nil {
		return false, err
	}
	if v != "true" && v != "false" {
		return false, fmt.Errorf("unexpected value %q", v)
	}
	return v == "true", nil
}

type failCommitter struct{ err error }

func (f failCommitter) CommitText(string) error { return f.err }

// Who ended a screen sharing period (the "by" of the log line)
const (
	endedByHelper   = "helper"   // the helper stopped it (capture_stop, disconnect, shutdown)
	endedByExternal = "external" // closed from outside (the stop button in the top bar, Mutter removing the monitor)
)

// releaseAll releases everything held and returns what it was, for the log: nothing in a secure input scene or after
// input from the key-input field.
func releaseAll(cp *capture, private bool) string {
	if cp.scene != nil {
		sc, _ := cp.scene.Scene()
		private = private || scene.Secure(sc)
	}
	released := cp.in.ReleaseAll()
	if private {
		return "(not logged)"
	}
	return released
}

// stopCapture stops screen sharing: releases pressed inputs, ends clipboard sharing, clears the clipboard if
// y2-remote's content is still there (D12), stops the encoder, closes the Mutter session and restores the IBus engine.
// (The clipboard comes before what can take long, so that it is also cleared when the helper is being stopped.)
// by and reason only say who ended it and why (no content). private: the last input came from the key-input field.
func (h *helper) stopCapture(cp *capture, by, reason string, private bool) {
	h.log.Info("released all pressed inputs", "reason", reason, "released", releaseAll(cp, private))
	cp.sound.stop()
	cp.cancel()
	if cp.clip != nil {
		cp.sess.WatchClipboard(nil)
		cp.clip.Close()
	}
	h.clearClipboard(cp, "stopping screen sharing", true)
	select {
	case <-cp.encDone:
	case <-time.After(5 * time.Second):
		h.log.Warn("timed out waiting for the encoder to stop")
	}
	if cp.scene != nil {
		if h.keeper != nil {
			h.keeper.WatchPassword(nil)
			h.keeper.WatchField(nil)
		}
		cp.scene.Close()
	}
	if err := cp.sess.Close(); err != nil {
		h.log.Warn("error while stopping the session", "err", err)
	}
	if cp.ibusOn {
		// Restore the global engine. Do not close the registering connection (closing it would unset the engine).
		// This can take long, so it comes after the end of the capture
		if err := h.keeper.Stop(); err != nil {
			h.log.Warn("cannot restore the IBus engine", "err", err)
		}
	}
	h.log.Info("screen sharing session ended", "by", by, "reason", reason)
}

// clearClipboard overwrites the clipboard with empty content if y2-remote wrote the current content and is still the
// owner (all: also content from clipboard sharing, D12; otherwise only committed text). Neither the content nor its
// length is logged.
func (h *helper) clearClipboard(cp *capture, why string, all bool) {
	cleared, err := cp.in.ClearClipboard(all)
	switch {
	case err != nil:
		h.log.Warn("cannot clear the clipboard written by y2-remote", "when", why, "err", err)
	case cleared:
		h.log.Info("cleared the clipboard written by y2-remote", "when", why)
	}
}

// serve handles one gateway connection. It holds a screen sharing session only between capture_start and
// capture_stop.
func (h *helper) serve(ctx context.Context, nc net.Conn) {
	defer nc.Close()
	// clipboard is declared always: if the Mutter clipboard cannot be enabled, transfers are refused with "disabled"
	caps := []string{ipc.CapTextInput, ipc.CapCaptureOnDemand, ipc.CapTextMethodSelect, ipc.CapClipboard,
		ipc.CapClipboardFiles, ipc.CapSecureInput, ipc.CapInputCounts, ipc.CapCaptureRecreate}
	if h.enc.Capture != "" && !h.captureBroken.Load() {
		// y2-capture is usable (if it becomes unusable the connection is closed, and the next one does not declare it)
		caps = append(caps, ipc.CapCursorMetadata)
	}
	if h.canSound {
		caps = append(caps, ipc.CapSound)
	}
	fit := h.canFit(ctx)
	if fit {
		caps = append(caps, ipc.CapFitScreen)
	}
	h.setScreen(nil, 0, 0) // every connection starts with the usual size
	h.sayNoLock(ctx)
	if h.keeper != nil {
		caps = append(caps, ipc.CapTextField)
	}
	// The host's keyboard layout (GNOME input sources), checked on every gateway connection
	readLayout := h.readLayout
	if readLayout == nil {
		readLayout = keylayout.Gsettings
	}
	layout, layoutFrom, lerr := keylayout.Detect(readLayout)
	if lerr != nil {
		h.log.Warn("cannot determine the host keyboard layout", "err", lerr)
	} else {
		h.log.Info("host keyboard layout", "layout", layout, "from", layoutFrom)
	}
	c, err := ipc.Handshake(nc, ipc.Hello{
		Role:           ipc.RoleHelper,
		Platform:       ipc.PlatformLinuxWayland,
		Capabilities:   caps,
		HostLayout:     layout,
		HostLayoutFrom: layoutFrom,
	}, 3*time.Second)
	if err != nil {
		h.log.Error("handshake failed; disconnecting", "err", err)
		return
	}
	h.log.Info("gateway connected (screen sharing does not start until a client connects)")
	defer h.log.Info("gateway connection ended")
	stop := context.AfterFunc(ctx, func() { c.Close() }) // stop Recv when exiting on a signal
	defer stop()

	l := &link{c: c, send: c.Send}
	if layout == ipc.LayoutUS || layout == ipc.LayoutJP {
		l.detected = layout
	}
	var cp *capture
	defer func() {
		if cp != nil {
			reason := "ipc_disconnect"
			if ctx.Err() != nil {
				reason = "shutdown"
			}
			h.stopCapture(cp, endedByHelper, reason, l.keyField)
			select {
			case <-cp.sess.Done(): // also stopped on the host: the next connection has to know
				h.reportClosedOutside(l)
			default:
			}
			h.deviceLeft()
		}
	}()

	// Messages are read in a goroutine so that a session closed from outside is handled while waiting for messages
	msgs := make(chan ipc.Message)
	recvErr := make(chan error, 1)
	quit := make(chan struct{})
	defer close(quit)
	endLockWatch := func() {} // ends reportLock
	defer func() { endLockWatch() }()
	go func() {
		for {
			m, err := c.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			select {
			case msgs <- m:
			case <-quit:
				return
			}
		}
	}()
	for {
		var closedOutside <-chan struct{}
		var fieldLook <-chan time.Time
		if cp != nil {
			closedOutside, fieldLook = cp.sess.Done(), cp.fieldLook
		}
		var m ipc.Message
		select {
		case <-fieldLook:
			cp.fieldLook = nil
			select {
			case <-closedOutside: // no longer ours: the next round ends it
			default:
				h.lookField(cp)
			}
			continue
		case m = <-msgs:
			// select takes either one when both are ready: what waited behind the stop must not be put into the host any
			// more (committed text does not go through the session, which would refuse it)
			select {
			case <-closedOutside:
				h.endClosedOutside(l, cp)
				cp = nil
				endLockWatch()
				endLockWatch = h.reportLock(ctx, l)
			default:
			}
		case err := <-recvErr:
			if ctx.Err() == nil && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				h.log.Error("received an invalid message; disconnecting", "err", err)
			}
			return
		case <-closedOutside:
			h.endClosedOutside(l, cp)
			cp = nil
			endLockWatch()
			endLockWatch = h.reportLock(ctx, l)
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && (ctl.Kind == ipc.CtrlCaptureStart || ctl.Kind == ipc.CtrlCaptureStop) {
			if ctl.Kind == ipc.CtrlCaptureStart {
				endLockWatch() // a late "locked" must not follow the scene of the new session
			}
			switch {
			case ctl.Kind == ipc.CtrlCaptureStart && cp == nil && h.recreateBlocked():
				h.log.Warn("screen sharing start refused (the session was closed from outside repeatedly)")
				h.refuseStart(l)
			case ctl.Kind == ipc.CtrlCaptureStart && cp == nil && h.closedUntold:
				h.log.Info("screen sharing start refused (it was stopped on the host, which the gateway was not told yet)")
				h.sendClosed(l, ipc.CaptureClosedExternal)
				endLockWatch = h.reportLock(ctx, l)
			case ctl.Kind == ipc.CtrlCaptureStart && cp == nil:
				h.log.Info("screen sharing start requested (a client connected)")
				var err error
				l.keyField = false // key_source starts as direct in every screen sharing period
				lockDue := h.deviceCame()
				cp, err = h.startCapture(ctx, l)
				if errors.Is(err, backend.ErrClosedOutside) {
					// Stopped on the host while it was starting
					h.log.Info("screen sharing was stopped on the host while it was starting")
					cp = nil
					h.reportClosedOutside(l)
					if lockDue {
						h.deviceLeft()
					}
					endLockWatch = h.reportLock(ctx, l)
				} else if err != nil {
					h.log.Error("cannot start the screen sharing session", "err", err)
					cp = nil
					if lockDue {
						h.deviceLeft()
					}
					// GNOME does not share the machine's own screen while it is locked: tell the client that this is why
					// there is no picture (not logged, as in startClipboard)
					if err := l.send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: h.lockScene(ctx)}); err != nil {
						h.log.Debug("cannot send input_scene", "err", err)
					}
					h.sendStartFailed(ctx, c)
				} else {
					h.deviceUses()
					sendTextMethod(c, cp)
					h.sendScrollPref(c)
					sendCursorMode(c, cp)
					go h.tellNoLock(ctx, c) // logind may take long
				}
			case ctl.Kind == ipc.CtrlCaptureStop && cp != nil:
				h.log.Info("screen sharing stop requested (no client left)")
				h.stopCapture(cp, endedByHelper, "capture_stop", l.keyField)
				select {
				case <-cp.sess.Done():
					// Also stopped on the host, at the same moment or while it was ending: the gateway has to know, so that
					// a client that connects again does not start it
					h.reportClosedOutside(l)
					endLockWatch()
					endLockWatch = h.reportLock(ctx, l)
				default:
				}
				h.deviceLeft()
				cp = nil
			}
			continue
		}
		if h.handleLink(l, cp, m) {
			continue
		}
		if ctl, ok := isSetScreen(m); ok {
			if fit {
				h.setScreen(cp, ctl.Width, ctl.Height)
			}
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlSetSound {
			h.setSound(ctx, l, cp, *ctl.Active && h.canSound)
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlSetTextMethod {
			// The client's switch button. Valid only for this session (in a new session the gateway asks for ibus)
			if cp != nil {
				h.log.Info("text input method switch requested", "method", ctl.Method)
				h.setTextMethod(cp, ctl.Method)
				sendTextMethod(c, cp)
			}
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlSetCursorMode {
			// The client's setting "draw the host cursor on the client". Switched without dropping the connection
			if cp != nil {
				h.setCursorMode(c, cp, ctl.Mode)
				sendCursorMode(c, cp)
			}
			continue
		}
		if cp == nil {
			if _, isCtl := m.(*ipc.Control); !isCtl {
				h.log.Debug("dropped input because the screen is not shared", "type", fmt.Sprintf("%T", m))
			}
			continue
		}
		h.handle(l, cp, m)
	}
}

// endClosedOutside ends a screen sharing period whose session was closed from outside: capture_closed to the gateway, then
// the same cleanup as a normal stop. In this order because the cleanup can take seconds, and until the gateway knows, a
// device that connects again in that time would start sharing again. The helper keeps running; the next capture_start
// creates a new session, unless the limit of external closes was reached.
func (h *helper) endClosedOutside(l *link, cp *capture) {
	cp.cancel() // no more video
	cp.sound.end()
	h.reportClosedOutside(l)
	h.stopCapture(cp, endedByExternal, "session_closed", l.keyField)
	h.deviceLeft()
}

// reportClosedOutside counts a close from outside and sends capture_closed.
func (h *helper) reportClosedOutside(l *link) {
	limited, closes := h.recordExternalClose()
	reason := ipc.CaptureClosedExternal
	if limited {
		reason = ipc.CaptureClosedRepeated
		h.log.Warn("screen sharing closed from outside repeatedly; not recreating for a while",
			"closes", closes, "window", externalCloseWindow.String())
	}
	h.sendClosed(l, reason)
}

// sendClosed sends capture_closed. If that fails, the gateway is told at its next capture_start instead.
func (h *helper) sendClosed(l *link, reason string) {
	err := l.send(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: reason})
	h.closedUntold = err != nil
	if err != nil {
		h.log.Debug("cannot send capture_closed", "err", err)
	}
}

// refuseStart answers a capture_start within the limit of external closes. A refusal that cannot be sent is not kept: it
// is no stop, and the next capture_start is refused again as long as the limit lasts.
func (h *helper) refuseStart(l *link) {
	if err := l.send(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedRepeated}); err != nil {
		h.log.Debug("cannot send capture_closed", "err", err)
		return
	}
	h.closedUntold = false // a stop that was still to be told is told with it
}

// watchField starts or stops telling the gateway whether a text field has the focus (text_field), until screen sharing
// ends. Not logged, and only possible while IBus gives this helper the fields.
func (h *helper) watchField(l *link, cp *capture, on bool) {
	if h.keeper == nil {
		return
	}
	if !on || cp == nil || !cp.ibusOn {
		h.keeper.WatchField(nil)
		if cp != nil {
			cp.fieldOn, cp.fieldLook = false, nil
		}
		return
	}
	cp.fieldOn = true
	h.keeper.WatchField(func(focused bool) {
		if err := l.send(&ipc.Control{Kind: ipc.CtrlTextField, Active: &focused}); err != nil {
			h.log.Debug("cannot send text_field", "err", err)
		}
	})
}

// fieldLookAfter is how long after a click, Tab or Enter lookField is called: by then the application has moved the focus,
// and GNOME Shell has selected the engine for it.
const fieldLookAfter = 200 * time.Millisecond

// movedFocus notes that a click, Tab or Enter was injected.
func (cp *capture) movedFocus() {
	cp.focusMoved = time.Now()
	if cp.fieldOn {
		cp.fieldLook = time.After(fieldLookAfter)
	}
}

// lookField finds the focus again if GNOME Shell selected another engine, as it does in password fields. Input that
// arrives meanwhile waits: keys typed while the engine changes can get lost.
func (h *helper) lookField(cp *capture) {
	cp.fieldLook = nil
	if cm, ok := cp.committer.(*ibus.Committer); ok && cp.fieldOn {
		if sc, _ := cp.scene.Scene(); sc != ipc.SceneLocked {
			cm.LookField()
		}
	}
}

// handleLink handles messages that concern the gateway connection or clipboard sharing rather than input: host_layout,
// watch_field, input_counts_request, CLIP_CONTROL and CLIP_DATA. It reports whether m was one of them.
func (h *helper) handleLink(l *link, cp *capture, m ipc.Message) bool {
	switch v := m.(type) {
	case *ipc.Control:
		switch v.Kind {
		case ipc.CtrlHostLayout:
			l.layout = v.Layout
			return true
		case ipc.CtrlWatchField:
			h.watchField(l, cp, *v.Active)
			return true
		case ipc.CtrlKeySource:
			// Sent on the same ordered stream as KEY: applies to the KEY messages that follow
			l.keyField = v.Source == ipc.KeySourceKeyField
			return true
		case ipc.CtrlInputCountsRequest:
			counts := l.counts
			l.counts = ipc.InputCounts{}
			if err := l.send(&ipc.Control{Kind: ipc.CtrlInputCounts, Counts: &counts}); err != nil {
				h.log.Debug("cannot send input_counts", "err", err)
			}
			return true
		}
	case *ipc.ClipControl:
		if v.Kind == ipc.ClipPolicyKind {
			p := *v.Policy
			l.policy = &p
		}
		switch {
		case cp != nil:
			cp.clip.HandleControl(v)
		case v.Kind == ipc.ClipOffer || v.Kind == ipc.ClipFetch:
			// Not sharing the screen: nothing is exchanged
			_ = l.send(&ipc.ClipControl{Kind: ipc.ClipReject, ID: v.ID, Reason: "disabled"})
		}
		return true
	case *ipc.ClipData:
		if cp != nil {
			cp.clip.HandleData(v)
		}
		return true
	}
	return false
}

// sendCursorMode tells the gateway the cursor drawing mode (only on connections that declared cursor_metadata).
func sendCursorMode(c *ipc.Conn, cp *capture) {
	if !c.Local().Has(ipc.CapCursorMetadata) {
		return
	}
	cp.cmu.Lock()
	mode := cp.cursorMode
	cp.cmu.Unlock()
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: mode, Modes: cp.cursorModes})
}

// setCursorMode switches the drawing mode (modes that are not usable are ignored).
//   - embedded: y2-capture overlays the cursor on the video, and "hidden" is sent to the client (no states after that)
//   - client: stop overlaying, and have y2-capture resend the current shape and state
//
// Shapes keep being sent in both modes (so the shapes the gateway remembers and the shapes y2-capture considers already
// sent never disagree).
func (h *helper) setCursorMode(c *ipc.Conn, cp *capture, mode string) {
	if !slices.Contains(cp.cursorModes, mode) {
		h.log.Info("unusable cursor drawing mode requested", "want", mode, "modes", cp.cursorModes)
		return
	}
	cp.cmu.Lock()
	prev := cp.cursorMode
	cp.cursorMode = mode
	if mode == ipc.CursorModeEmbedded && prev != mode {
		// "Hidden" (the position has no meaning, so the center). Sent while holding cmu to keep the order with state
		// messages
		_ = c.Send(&ipc.CursorState{X: 0.5, Y: 0.5})
	}
	cp.cmu.Unlock()
	if prev == mode {
		return
	}
	h.log.Info("cursor drawing mode switched", "mode", mode)
	h.enc.SetEmbed(mode == ipc.CursorModeEmbedded)
	if mode == ipc.CursorModeClient {
		h.enc.ResendCursor()
	}
}

// handle injects input. The secure input scene is decided here, at the time of injection, before anything is logged
// or counted (docs/SECURE-INPUT.md): in the locked and password scenes no per-input debug line is written (not for
// keys, text, buttons or wheels), committed text is typed as keystrokes on the host layout, and only
// secure_input_sends is counted.
func (h *helper) handle(l *link, cp *capture, m ipc.Message) {
	in := cp.in
	var err error
	secure := false
	switch v := m.(type) {
	case *ipc.Motion:
		cp.moves.Injected(v.X, v.Y)
		err = in.Motion(v.X, v.Y)
	case *ipc.Button:
		sc, _ := cp.scene.Scene()
		if secure = scene.Secure(sc); !secure {
			h.log.Debug("BUTTON", "seq", v.N, "buttons", v.Buttons)
		}
		cp.moves.Injected(v.X, v.Y)
		err = in.Button(v.X, v.Y, v.Buttons)
		cp.movedFocus()
	case *ipc.Wheel:
		sc, _ := cp.scene.Scene()
		if secure = scene.Secure(sc); !secure {
			h.log.Debug("WHEEL", "seq", v.N, "dx", v.DX, "dy", v.DY)
		}
		cp.moves.Injected(v.X, v.Y)
		err = in.Wheel(v.X, v.Y, v.DX, v.DY)
	case *ipc.Key:
		if v.Code == "Tab" || v.Code == "Enter" || v.Code == "NumpadEnter" {
			cp.movedFocus()
		}
		sc, period := cp.scene.Scene()
		if secure = scene.Secure(sc); secure {
			err = in.KeyQuiet(v.Code, v.Down)
			if err == nil && v.Down {
				cp.countSecure(l, period)
			}
			break
		}
		if l.keyField { // nothing is recorded about the key-input field, not even the number of keys
			secure = true
			err = in.KeyQuiet(v.Code, v.Down)
			break
		}
		// Character keys are masked (so passwords typed as key input do not end up in the log)
		h.log.Debug("KEY", "seq", v.N, "code", keymap.LogName(v.Code), "down", v.Down)
		err = in.Key(v.Code, v.Down)
		// Only keys pressed on the client's keyboard in the normal scene are counted (not the key-input field, not
		// with the lock state unknown)
		if err == nil && v.Down && sc == ipc.SceneNormal {
			l.counts.Keys++
		}
	case *ipc.Text:
		secure, err = h.enterText(l, cp, v, cp.focusMoved)
		if errors.Is(err, ibus.ErrPasswordField) {
			secure, err = h.enterText(l, cp, v, time.Now())
		}
	case *ipc.Control:
		switch v.Kind {
		case ipc.CtrlKeyframeRequest:
			// On the y2-capture path the next frame is made a keyframe. On the pipewiresrc path an IDR arrives every
			// GOP (1 second)
			h.log.Debug("keyframe request")
			h.enc.RequestKeyframe()
		case ipc.CtrlReleaseAll:
			h.log.Info("received release_all", "released", releaseAll(cp, l.keyField))
		case ipc.CtrlSetVideo:
			h.log.Warn("set_video is not supported (set -fps and -max-width at startup)",
				"size", fmt.Sprintf("%dx%d", v.Width, v.Height), "fps", v.FPS)
		}
	}
	switch {
	case err != nil && secure:
		// Nothing about the input (not even its type)
		h.log.Warn("input injection failed in a secure input scene")
	case err != nil:
		h.log.Warn("input injection failed", "type", fmt.Sprintf("%T", m), "err", err)
	}
	// Committed text dropped because no text input has the focus on the host (letters and digits still arrive as
	// keys, so the user would not notice): tell the client, at most once per second, without anything about the text
	dropped := errors.Is(err, ibus.ErrNoFocus) || errors.Is(err, ibus.ErrPasswordField)
	if _, ok := m.(*ipc.Text); ok && dropped && time.Since(l.undeliveredAt) >= time.Second {
		l.undeliveredAt = time.Now()
		if serr := l.send(&ipc.Control{Kind: ipc.CtrlTextUndelivered}); serr != nil {
			h.log.Debug("cannot send text_undelivered", "err", serr)
		}
	}
}

// enterText enters committed text. secure: it was handled as text for a secure input scene. moved is when the focus may
// have moved last. The error ibus.ErrPasswordField means that a password field got the focus meanwhile.
func (h *helper) enterText(l *link, cp *capture, v *ipc.Text, moved time.Time) (secure bool, err error) {
	password := false
	if cm, ok := cp.committer.(*ibus.Committer); ok {
		// The scene can be out of date: GNOME Shell selects another engine in password fields
		if sc, _ := cp.scene.Scene(); sc != ipc.SceneLocked {
			password = cm.ToPassword(moved)
		}
	}
	sc, period := cp.scene.SceneForText()
	// With the lock state unknown the clipboard is never used, so the clipboard method types keystrokes too
	if password || scene.Secure(sc) || (sc == ipc.SceneUnknown && cp.method == ipc.TextMethodClipboard) {
		// Texts for password fields one after the other count once, whatever the scene says
		if password && cp.passwordRun {
			period = cp.securePeriod
		} else if password && !scene.Secure(sc) {
			cp.securePeriod = 0
		}
		err = h.typeSecure(l, cp, v.Text, period)
		cp.passwordRun = cp.passwordRun || password && cp.securePeriod == period
		return true, err
	}
	if cm, ok := cp.committer.(*ibus.Committer); ok && cp.method == ipc.TextMethodClipboard && cm.PasswordNow() {
		return true, ibus.ErrPasswordField // CommitText looks by itself; pasting does not go through it
	}
	if err = cp.in.Text(v.Text); errors.Is(err, ibus.ErrPasswordField) {
		return true, err
	}
	cp.passwordRun = false
	// The content is never logged (only the length)
	h.log.Debug("TEXT", "seq", v.N, "bytes", len(v.Text))
	if err == nil {
		n := uint64(utf8.RuneCountInString(v.Text))
		if cp.method == ipc.TextMethodClipboard {
			l.counts.TextClipboard++
			l.counts.TextClipboardChars += n
		} else {
			l.counts.TextIBus++
			l.counts.TextIBusChars += n
		}
	}
	return false, err
}

// typeSecure types committed text as keystrokes on the host layout (the gateway's host_layout, or the detected
// layout). Text with a character that cannot be typed is not typed at all; the gateway is told with
// secure_input_refused (no content, no count). The clipboard is never used.
func (h *helper) typeSecure(l *link, cp *capture, text string, period uint64) error {
	layout := l.layout
	if layout == "" {
		layout = l.detected
	}
	err := cp.in.TypeText(text, func(r rune) (string, bool, bool) {
		k, ok := keychars.Lookup(layout, r)
		return k.Code, k.Shift, ok
	})
	if errors.Is(err, inject.ErrUntypeable) {
		if serr := l.send(&ipc.Control{Kind: ipc.CtrlSecureInputRefused}); serr != nil {
			h.log.Debug("cannot send secure_input_refused", "err", serr)
		}
		return nil
	}
	if err == nil {
		cp.countSecure(l, period)
	}
	return err
}

// countSecure counts input in a secure scene: only the number of secure scene periods with input.
func (cp *capture) countSecure(l *link, period uint64) {
	if cp.securePeriod != period {
		cp.securePeriod = period
		l.counts.SecureInputSends++
	}
}
