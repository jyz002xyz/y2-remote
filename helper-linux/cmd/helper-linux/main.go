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
// If the session is closed from outside (for example with the stop button in the top bar), the user's intent is
// respected: the helper exits without restarting (exit code 3).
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

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keylayout"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// exitClosedByUser is the exit code used when the session was closed from outside.
const exitClosedByUser = 3

func main() {
	defSock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sock := flag.String("socket", defSock, "IPC socket to listen on")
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
	debug := flag.Bool("debug", false, "write debug logs (input type and code; never the content of TEXT)")
	flag.String(conffile.FlagName, "", "config file (if given, only that file is read; none reads no file; default "+strings.Join(conffile.Paths("helper"), " and ")+")")
	confFiles, err := conffile.Load(flag.CommandLine, "helper", os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "refusing to start:", err)
		os.Exit(2)
	}
	flag.Parse()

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
		os.Exit(2)
	}
	if *fps < 1 || *fps > 60 {
		log.Error("fps must be between 1 and 60", "fps", *fps)
		os.Exit(2)
	}
	vw, vh, err := parseSize(*virtualSize)
	if err != nil {
		log.Error("invalid -virtual-size", "err", err)
		os.Exit(2)
	}
	switch *capture {
	case mutter.CaptureAuto, mutter.CaptureMonitor, mutter.CaptureVirtual:
	default:
		log.Error("-capture must be auto, monitor or virtual", "capture", *capture)
		os.Exit(2)
	}
	switch *encoder {
	case video.Auto, video.VA, video.X264:
	default:
		log.Error("-encoder must be auto, va or x264", "encoder", *encoder)
		os.Exit(2)
	}
	switch *textMethod {
	case "auto", "ibus", "clipboard":
	default:
		log.Error("-text-method must be auto, ibus or clipboard", "text_method", *textMethod)
		os.Exit(2)
	}
	if _, err := exec.LookPath(*gst); err != nil {
		log.Error("gst-launch-1.0 not found (see scripts/setup-helper-linux.sh)", "err", err)
		os.Exit(1)
	}
	if *cursorMode != cursorAuto && *cursorMode != cursorEmbedded {
		log.Error("-cursor must be auto or embedded", "cursor", *cursorMode)
		os.Exit(2)
	}
	capPath := ""
	if *cursorMode == cursorAuto {
		capPath = findCapture(*captureBin, log)
	}

	h := &helper{
		log: log,
		opener: &mutter.Opener{Capture: *capture, Monitor: *monitor, Log: log,
			VirtualWidth: vw, VirtualHeight: vh, VirtualRefresh: float64(*fps)},
		enc: &video.Encoder{Gst: *gst, Capture: capPath, Choice: *encoder, Log: log,
			Params: video.Params{FPS: *fps, BitrateKbps: *bitrate, MaxWidth: *maxWidth}},
		paste:      paste,
		textMethod: *textMethod,
	}
	if *textMethod != "clipboard" {
		state, err := ibus.StatePath()
		if err != nil {
			log.Error("cannot determine where to record the IBus engine", "err", err)
			os.Exit(1)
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
		os.Exit(1)
	}
	log.Info("listening", "socket", *sock, "backend", h.opener.Name(), "encoder", *encoder,
		"capture", *capture, "cursor", orDefault(capPath, "embedded"), "monitor", orDefault(*monitor, "primary"), "virtual_size", fmt.Sprintf("%dx%d", vw, vh), "text_method", *textMethod, "dbus", os.Getenv("DBUS_SESSION_BUS_ADDRESS"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); l.Close() }()

	var busy atomic.Bool
	closedByUser := make(chan struct{})
	go func() {
		<-closedByUser
		stop()
	}()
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
			if err := h.serve(ctx, c); errors.Is(err, errClosedByUser) {
				close(closedByUser)
				return
			} else if err != nil {
				log.Error("cannot start the session; accepting the next connection in 3 seconds", "err", err)
				time.Sleep(3 * time.Second)
			}
		}()
	}
	// Wait for serve's cleanup (release everything and stop the session) to finish
	for i := 0; i < 50 && busy.Load(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if h.keeper != nil {
		// Close the registering connection. Closing it unsets the global engine, so check and set it again with a
		// non-registering connection
		if err := h.keeper.Close(); err != nil {
			log.Warn("could not restore the IBus engine; please select the input source again", "err", err)
		}
	}
	select {
	case <-closedByUser:
		log.Warn("exiting because the screen sharing session was closed from outside (start the helper again to resume)")
		os.Exit(exitClosedByUser)
	default:
	}
	log.Info("exited")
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
	enc           *video.Encoder
	paste         []uint32
	textMethod    string       // -text-method
	keeper        *ibus.Keeper // connection that registered the IBus engine (nil with -text-method clipboard)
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

// errClosedByUser means the session was closed from outside.
var errClosedByUser = errors.New("session was closed from outside")

// startCapture starts screen sharing: the Mutter session, the encoder and the IBus engine.
// closedByUser is called when the session is closed from outside.
func (h *helper) startCapture(ctx context.Context, c *ipc.Conn, closedByUser func()) (*capture, error) {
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

	cctx, cancel := context.WithCancel(ctx)
	cp.cancel = cancel
	go func() {
		defer close(cp.encDone)
		err := h.enc.Run(cctx, st, func(i video.Info) {
			h.log.Info("video parameters", "encoder", i.Encoder, "size", fmt.Sprintf("%dx%d", i.Width, i.Height), "fps", i.FPS)
			_ = c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: i.Width, Height: i.Height, FPS: i.FPS, Encoder: i.Encoder})
		}, func(f video.Frame) error {
			return c.Send(&ipc.VideoFrame{PTSMicros: f.PTSMicro, Keyframe: f.Keyframe, Data: f.Data})
		})
		if err != nil && cctx.Err() == nil {
			if errors.Is(err, video.ErrCaptureBroken) {
				// From now on draw the cursor into the video (the gateway's reconnect recreates the session in that mode)
				h.captureBroken.Store(true)
				h.log.Warn("y2-capture is not usable; falling back to drawing the cursor into the video; closing the connection to recreate the session", "err", err)
			} else {
				// Do not continue while video cannot be sent. Close the connection and start again on the gateway's
				// reconnect (which sends capture_start again)
				h.log.Warn("video output stopped; closing the connection", "err", err)
			}
			c.Close()
		}
	}()
	go func() {
		select {
		case <-sess.Done():
			closedByUser()
		case <-cctx.Done():
		}
	}()
	return cp, nil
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
		h.clearClipboard(cp, "switched back to IBus")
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gsettings", "get", "org.gnome.desktop.peripherals.touchpad", "natural-scroll").Output()
	v := strings.TrimSpace(string(out))
	if err != nil || (v != "true" && v != "false") {
		h.log.Warn("cannot read the host scroll direction setting (the client uses its default direction)", "err", err, "value", v)
		return
	}
	natural := v == "true"
	h.log.Info("host scroll direction (touchpad natural scrolling)", "natural", natural)
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlScrollPref, Natural: &natural})
}

type failCommitter struct{ err error }

func (f failCommitter) CommitText(string) error { return f.err }

// stopCapture stops screen sharing: releases pressed inputs, stops the encoder, restores the IBus engine and closes
// the Mutter session.
func (h *helper) stopCapture(cp *capture, reason string) {
	h.log.Info("released all pressed inputs", "reason", reason, "released", cp.in.ReleaseAll())
	cp.cancel()
	select {
	case <-cp.encDone:
	case <-time.After(5 * time.Second):
		h.log.Warn("timed out waiting for the encoder to stop")
	}
	if cp.ibusOn {
		// Restore the global engine. Do not close the registering connection (closing it would unset the engine)
		if err := h.keeper.Stop(); err != nil {
			h.log.Warn("cannot restore the IBus engine", "err", err)
		}
	}
	h.clearClipboard(cp, "stopping screen sharing")
	if err := cp.sess.Close(); err != nil {
		h.log.Warn("error while stopping the session", "err", err)
	}
	h.log.Info("screen sharing session stopped")
}

// clearClipboard overwrites the clipboard with empty content if what was written there for committed text is still
// in use. Neither the content nor its length is logged.
func (h *helper) clearClipboard(cp *capture, why string) {
	cleared, err := cp.in.ClearClipboard()
	switch {
	case err != nil:
		h.log.Warn("cannot clear the clipboard written for committed text", "when", why, "err", err)
	case cleared:
		h.log.Info("cleared the clipboard written for committed text", "when", why)
	}
}

// serve handles one gateway connection. It holds a screen sharing session only between capture_start and
// capture_stop.
func (h *helper) serve(ctx context.Context, nc net.Conn) error {
	defer nc.Close()
	caps := []string{ipc.CapTextInput, ipc.CapCaptureOnDemand, ipc.CapTextMethodSelect}
	if h.enc.Capture != "" && !h.captureBroken.Load() {
		// y2-capture is usable (if it becomes unusable the connection is closed, and the next one does not declare it)
		caps = append(caps, ipc.CapCursorMetadata)
	}
	// The host's keyboard layout (GNOME input sources), checked on every gateway connection
	layout, layoutFrom, lerr := keylayout.Detect(keylayout.Gsettings)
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
		return nil
	}
	h.log.Info("gateway connected (screen sharing does not start until a client connects)")
	defer h.log.Info("gateway connection ended")
	stop := context.AfterFunc(ctx, func() { c.Close() }) // stop Recv when exiting on a signal
	defer stop()

	var cp *capture
	var closed atomic.Bool
	defer func() {
		if cp != nil {
			reason := "ipc_disconnect"
			if ctx.Err() != nil {
				reason = "shutdown"
			}
			h.stopCapture(cp, reason)
		}
	}()
	for {
		m, err := c.Recv()
		if err != nil {
			if ctx.Err() == nil && !closed.Load() && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				h.log.Error("received an invalid message; disconnecting", "err", err)
			}
			break
		}
		if ctl, ok := m.(*ipc.Control); ok && (ctl.Kind == ipc.CtrlCaptureStart || ctl.Kind == ipc.CtrlCaptureStop) {
			switch {
			case ctl.Kind == ipc.CtrlCaptureStart && cp == nil:
				h.log.Info("screen sharing start requested (a client connected)")
				cp, err = h.startCapture(ctx, c, func() { closed.Store(true); c.Close() })
				if err != nil {
					h.log.Error("cannot start the screen sharing session", "err", err)
					cp = nil
				} else {
					sendTextMethod(c, cp)
					h.sendScrollPref(c)
					sendCursorMode(c, cp)
				}
			case ctl.Kind == ipc.CtrlCaptureStop && cp != nil:
				h.log.Info("screen sharing stop requested (no client left)")
				h.stopCapture(cp, "capture_stop")
				cp = nil
			}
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
		h.handle(cp, m)
	}
	if closed.Load() {
		return errClosedByUser
	}
	return nil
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

func (h *helper) handle(cp *capture, m ipc.Message) {
	in := cp.in
	var err error
	switch v := m.(type) {
	case *ipc.Motion:
		cp.moves.Injected(v.X, v.Y)
		err = in.Motion(v.X, v.Y)
	case *ipc.Button:
		h.log.Debug("BUTTON", "seq", v.N, "buttons", v.Buttons)
		cp.moves.Injected(v.X, v.Y)
		err = in.Button(v.X, v.Y, v.Buttons)
	case *ipc.Wheel:
		h.log.Debug("WHEEL", "seq", v.N, "dx", v.DX, "dy", v.DY)
		cp.moves.Injected(v.X, v.Y)
		err = in.Wheel(v.X, v.Y, v.DX, v.DY)
	case *ipc.Key:
		// Character keys are masked (so passwords typed as key input do not end up in the log)
		h.log.Debug("KEY", "seq", v.N, "code", keymap.LogName(v.Code), "down", v.Down)
		err = in.Key(v.Code, v.Down)
	case *ipc.Text:
		// The content is never logged (only the length)
		h.log.Debug("TEXT", "seq", v.N, "bytes", len(v.Text))
		err = in.Text(v.Text)
	case *ipc.Control:
		switch v.Kind {
		case ipc.CtrlKeyframeRequest:
			// On the y2-capture path the next frame is made a keyframe. On the pipewiresrc path an IDR arrives every
			// GOP (1 second)
			h.log.Debug("keyframe request")
			h.enc.RequestKeyframe()
		case ipc.CtrlReleaseAll:
			h.log.Info("received release_all", "released", in.ReleaseAll())
		case ipc.CtrlSetVideo:
			h.log.Warn("set_video is not supported (set -fps and -max-width at startup)",
				"size", fmt.Sprintf("%dx%d", v.Width, v.Height), "fps", v.FPS)
		}
	}
	if err != nil {
		h.log.Warn("input injection failed", "type", fmt.Sprintf("%T", m), "err", err)
	}
}
