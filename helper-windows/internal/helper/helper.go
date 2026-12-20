// Package helper is the IPC side of the Windows helpers (docs/HELPER-WINDOWS.md): the HELLO exchange, screen sharing
// between capture_start and capture_stop, input, committed text, secure input, cursor metadata and the desktop
// reports of the secure helper. It has the same message handling structure as helper-linux.
//
// The system parts (y2-wincap, SendInput, the clipboard, UI Automation, the input desktop) are given as interfaces, so
// that the whole message handling is tested on every operating system with fakes.
package helper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

// Encoder is a y2-wincap runner (video.Encoder).
type Encoder interface {
	Run(ctx context.Context, out func(video.Frame) error) error
	RequestKeyframe()
	ResendCursor()
}

// TextClipboard is what the `clipboard` text method needs (clipboard.Win32).
type TextClipboard interface {
	WriteText(string) error
	ClearIfOwned() (bool, error)
}

// Config are the parts of one helper.
type Config struct {
	// Secure is the helper of the secure desktop (SYSTEM, Winlogon): every TEXT is typed as keystrokes, the clipboard
	// is never used, and input is accepted only while the secure desktop is the input desktop
	Secure bool
	Log    *slog.Logger
	// NewEncoder creates the y2-wincap runner for one screen sharing period; onMeta receives its metadata messages
	NewEncoder func(onMeta func(cursor.Event)) Encoder
	Sender     input.Sender
	// Clipboard enables the `clipboard` text method (user helper only; nil: Unicode key events only)
	Clipboard TextClipboard
	// DetectLayout returns the host's keyboard layout for HELLO and secure input
	DetectLayout func() (layout, from string)
	// PasswordFocused reports whether the focused element is a password field (UI Automation IsPassword). nil means it
	// cannot be detected (the scene is then always normal on the default desktop; the key-input field is the fallback)
	PasswordFocused func() bool
	// Desktop is the input desktop state (secure helper only)
	Desktop *desktop.State
	// ForegroundElevated reports whether the foreground window belongs to a process with a higher integrity level
	// than the helper (UIPI then drops all injected input, docs/HELPER-WINDOWS.md D9). known is false when it cannot be
	// told (no foreground window, or its process cannot be queried); that counts as not blocked. User helper only; nil
	// disables the check
	ForegroundElevated func() (elevated, known bool)
	// ForegroundPoll is how often ForegroundElevated is checked while screen sharing runs (default 500 ms)
	ForegroundPoll time.Duration
	// PasteSettle is how long to wait after pasting before the next input (the target reads the clipboard
	// asynchronously)
	PasteSettle time.Duration
	// EncoderName, FPS and MaxWidth are reported in video_info (the parameters y2-wincap was started with)
	EncoderName string
	FPS         int
	MaxWidth    int
}

// Helper serves gateway connections one at a time.
type Helper struct{ cfg Config }

// New creates a Helper.
func New(cfg Config) *Helper {
	if cfg.EncoderName == "" {
		cfg.EncoderName = "mf_h264"
	}
	if cfg.FPS == 0 {
		cfg.FPS = 30
	}
	if cfg.ForegroundPoll <= 0 {
		cfg.ForegroundPoll = 500 * time.Millisecond
	}
	return &Helper{cfg: cfg}
}

// capabilities are declared in HELLO.
func (h *Helper) capabilities() []string {
	caps := []string{ipc.CapTextInput, ipc.CapCaptureOnDemand, ipc.CapTextMethodSelect, ipc.CapCursorMetadata,
		ipc.CapSecureInput, ipc.CapInputCounts}
	if h.cfg.Secure {
		caps = append(caps, ipc.CapSecureDesktop)
	}
	return caps
}

// textMethods are the usable text methods; the first is the default.
func (h *Helper) textMethods() []string {
	if h.cfg.Secure || h.cfg.Clipboard == nil {
		return []string{ipc.TextMethodKeyEvent}
	}
	return []string{ipc.TextMethodKeyEvent, ipc.TextMethodClipboard}
}

// session is the state of one gateway connection.
type session struct {
	h   *Helper
	c   *ipc.Conn
	log *slog.Logger
	cp  *capture

	layout      string // host layout for secure input (CONTROL host_layout, else the detected one)
	method      string // current text method
	counts      ipc.InputCounts
	scene       string // last scene sent
	secureTyped bool   // something was typed in the current secure scene (counted once in SecureInputSends)
	keyField    bool   // key_source: the following KEY messages come from the key-input field (never counted)
}

// capture is one screen sharing period.
type capture struct {
	in      *input.Injector
	enc     Encoder
	cancel  context.CancelFunc
	encDone chan struct{}

	moves     cursor.HostMoves
	cmu       sync.Mutex
	fw, fh    int
	badShapes map[uint32]bool
}

// Serve handles one gateway connection until it ends or ctx is cancelled.
func (h *Helper) Serve(ctx context.Context, nc net.Conn) error {
	defer nc.Close()
	log := h.cfg.Log
	layout, from := "", ""
	if h.cfg.DetectLayout != nil {
		layout, from = h.cfg.DetectLayout()
	}
	platform := ipc.PlatformWindows
	c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleHelper, Platform: platform, Capabilities: h.capabilities(),
		HostLayout: layout, HostLayoutFrom: from}, 3*time.Second)
	if err != nil {
		log.Error("handshake failed; disconnecting", "err", err)
		return nil
	}
	log.Info("gateway connected (screen sharing does not start until a client connects)", "secure_desktop_helper", h.cfg.Secure, "host_layout", layout)
	defer log.Info("gateway connection ended")
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	s := &session{h: h, c: c, log: log, method: h.textMethods()[0]}
	if layout == ipc.LayoutUS || layout == ipc.LayoutJP {
		s.layout = layout
	}
	var wg sync.WaitGroup
	dctx, dcancel := context.WithCancel(ctx)
	defer func() { dcancel(); wg.Wait() }()
	if h.cfg.Secure && h.cfg.Desktop != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.reportDesktop(dctx) }()
	}
	defer func() {
		if s.cp != nil {
			s.stopCapture("ipc_disconnect")
		}
	}()
	for {
		m, err := c.Recv()
		if err != nil {
			if ctx.Err() == nil && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				log.Error("received an invalid message; disconnecting", "err", err)
			}
			return nil
		}
		s.handle(ctx, m)
	}
}

// reportDesktop sends CONTROL desktop now and after every change (secure helper). When the secure desktop stops
// being the input desktop, held keys and buttons are released at once.
func (s *session) reportDesktop(ctx context.Context) {
	ch, cancel := s.h.cfg.Desktop.Subscribe()
	defer cancel()
	if v, known := s.h.cfg.Desktop.Get(); known {
		s.sendDesktop(v)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case v := <-ch:
			s.sendDesktop(v)
		}
	}
}

func (s *session) sendDesktop(active bool) {
	if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlDesktop, Active: &active}); err != nil {
		s.log.Debug("cannot send desktop", "err", err)
	}
}

// secureDesktopActive reports whether the secure helper may inject (its desktop is the input desktop).
func (s *session) secureDesktopActive() bool {
	if s.h.cfg.Desktop == nil {
		return false
	}
	v, known := s.h.cfg.Desktop.Get()
	return v && known
}

func (s *session) handle(ctx context.Context, m ipc.Message) {
	if ctl, ok := m.(*ipc.Control); ok {
		s.control(ctx, ctl)
		return
	}
	if s.cp == nil {
		s.log.Debug("dropped input because the screen is not shared", "type", fmt.Sprintf("%T", m))
		return
	}
	if s.h.cfg.Secure && !s.secureDesktopActive() {
		// The SYSTEM helper never injects into the normal desktop (docs/HELPER-WINDOWS.md D6)
		return
	}
	in := s.cp.in
	var err error
	switch v := m.(type) {
	case *ipc.Motion:
		s.cp.moves.Injected(v.X, v.Y)
		err = in.Motion(v.X, v.Y)
	case *ipc.Button:
		s.cp.moves.Injected(v.X, v.Y)
		err = in.Button(v.X, v.Y, v.Buttons)
	case *ipc.Wheel:
		s.cp.moves.Injected(v.X, v.Y)
		err = in.Wheel(v.X, v.Y, v.DX, v.DY)
	case *ipc.Key:
		scene := s.currentScene()
		if scene == ipc.SceneNormal {
			// character keys are masked, so passwords typed as key input do not end up in the log
			s.log.Debug("KEY", "seq", v.N, "code", input.LogName(v.Code), "down", v.Down)
		}
		err = in.Key(v.Code, v.Down)
		// only keys pressed on the client's keyboard in the normal scene are counted (not the key-input field)
		if err == nil && v.Down && scene == ipc.SceneNormal && !s.keyField {
			s.counts.Keys++
		}
	case *ipc.Text:
		err = s.text(v)
	}
	if err != nil {
		s.log.Warn("input injection failed", "type", fmt.Sprintf("%T", m), "err", err)
	}
}

// currentScene decides the scene at the time of injection and tells the gateway when it changed (before the input is
// handled, so the client's HUD and the gateway's counting follow the decision).
func (s *session) currentScene() string {
	scene := ipc.SceneNormal
	switch {
	case s.h.cfg.Secure:
		scene = ipc.SceneLocked
	case s.h.cfg.PasswordFocused != nil && s.h.cfg.PasswordFocused():
		scene = ipc.ScenePassword
	}
	if scene != s.scene {
		s.scene = scene
		s.secureTyped = false
		if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: scene}); err != nil {
			s.log.Debug("cannot send input_scene", "err", err)
		}
	}
	return scene
}

// text enters committed text. In secure scenes it is typed as keystrokes on the host's layout and nothing about it is
// logged or counted except SecureInputSends.
func (s *session) text(t *ipc.Text) error {
	if scene := s.currentScene(); scene != ipc.SceneNormal {
		err := s.cp.in.TypeSecure(t.Text, s.lookup())
		if input.IsUntypeable(err) {
			if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlSecureInputRefused}); err != nil {
				s.log.Debug("cannot send secure_input_refused", "err", err)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if !s.secureTyped {
			s.secureTyped = true
			s.counts.SecureInputSends++
		}
		return nil
	}
	s.log.Debug("TEXT", "seq", t.N, "method", s.method)
	switch s.method {
	case ipc.TextMethodClipboard:
		if err := s.h.cfg.Clipboard.WriteText(t.Text); err != nil {
			return err
		}
		if err := s.cp.in.Paste(); err != nil {
			return err
		}
		s.counts.TextClipboard++
		s.counts.TextClipboardChars += uint64(utf8.RuneCountInString(t.Text))
		time.Sleep(s.h.cfg.PasteSettle)
		return nil
	default:
		if err := s.cp.in.Unicode(t.Text); err != nil {
			return err
		}
		s.counts.TextKeyEvent++
		s.counts.TextKeyEventChars += uint64(utf8.RuneCountInString(t.Text))
		return nil
	}
}

// lookup is the character table of the host layout (an unknown layout types nothing: every character is refused).
func (s *session) lookup() input.KeyLookup {
	layout := s.layout
	return func(r rune) (string, bool, bool) {
		k, ok := keychars.Lookup(layout, r)
		return k.Code, k.Shift, ok
	}
}

func (s *session) control(ctx context.Context, v *ipc.Control) {
	switch v.Kind {
	case ipc.CtrlCaptureStart:
		if s.cp == nil {
			s.log.Info("screen sharing start requested (a client connected)")
			s.startCapture(ctx)
		}
	case ipc.CtrlCaptureStop:
		if s.cp != nil {
			s.log.Info("screen sharing stop requested (no client left)")
			s.stopCapture("capture_stop")
		}
	case ipc.CtrlSetTextMethod:
		s.setTextMethod(v.Method)
		s.sendTextMethod()
	case ipc.CtrlSetCursorMode:
		if v.Mode != ipc.CursorModeClient {
			s.log.Info("unusable cursor drawing mode requested", "want", v.Mode)
		}
		s.sendCursorMode()
	case ipc.CtrlHostLayout:
		s.layout = v.Layout
		s.log.Info("host layout for secure input set by the gateway", "layout", v.Layout)
	case ipc.CtrlKeySource:
		// sent on the same ordered stream as KEY: applies to the KEY messages that follow
		s.keyField = v.Source == ipc.KeySourceKeyField
	case ipc.CtrlInputCountsRequest:
		c := s.counts
		s.counts = ipc.InputCounts{}
		if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlInputCounts, Counts: &c}); err != nil {
			s.log.Debug("cannot send input_counts", "err", err)
		}
	case ipc.CtrlKeyframeRequest:
		if s.cp != nil {
			s.cp.enc.RequestKeyframe()
		}
	case ipc.CtrlReleaseAll:
		if s.cp != nil {
			s.log.Info("received release_all", "released", s.cp.in.ReleaseAll())
		}
	case ipc.CtrlSetVideo:
		s.log.Warn("set_video is not supported (set -fps and -max-width at startup)",
			"size", fmt.Sprintf("%dx%d", v.Width, v.Height), "fps", v.FPS)
	}
}

func (s *session) setTextMethod(method string) {
	if !slices.Contains(s.h.textMethods(), method) {
		s.log.Info("requested text input method is not usable; keeping the current one", "requested", method, "method", s.method)
		return
	}
	prev := s.method
	s.method = method
	if prev == ipc.TextMethodClipboard && method != prev {
		s.clearClipboard("switched away from the clipboard method")
	}
	s.log.Info("text input method", "method", method)
}

func (s *session) sendTextMethod() {
	if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: s.method, Methods: s.h.textMethods()}); err != nil {
		s.log.Debug("cannot send text_method", "err", err)
	}
}

func (s *session) sendCursorMode() {
	if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: ipc.CursorModeClient, Modes: []string{ipc.CursorModeClient}}); err != nil {
		s.log.Debug("cannot send cursor_mode", "err", err)
	}
}

// clearClipboard clears what the clipboard text method wrote, if it is still the current content (D12).
func (s *session) clearClipboard(why string) {
	if s.h.cfg.Clipboard == nil {
		return
	}
	cleared, err := s.h.cfg.Clipboard.ClearIfOwned()
	switch {
	case err != nil:
		s.log.Warn("cannot clear the clipboard written for committed text", "when", why, "err", err)
	case cleared:
		s.log.Info("cleared the clipboard written for committed text", "when", why)
	}
}

func (s *session) startCapture(ctx context.Context) {
	cp := &capture{in: input.New(s.h.cfg.Sender, s.log), encDone: make(chan struct{}), badShapes: map[uint32]bool{}}
	cp.enc = s.h.cfg.NewEncoder(func(ev cursor.Event) { s.onMeta(cp, ev) })
	cctx, cancel := context.WithCancel(ctx)
	cp.cancel = cancel
	s.cp = cp
	s.secureTyped = false
	s.keyField = false // key_source starts as direct in every screen sharing period
	go func() {
		defer close(cp.encDone)
		err := cp.enc.Run(cctx, func(f video.Frame) error {
			return s.c.Send(&ipc.VideoFrame{PTSMicros: f.PTSMicro, Keyframe: f.Keyframe, Data: f.Data})
		})
		if err != nil && cctx.Err() == nil {
			// Do not continue while video cannot be sent: close the connection; the gateway reconnects and sends
			// capture_start again
			s.log.Warn("video output stopped; closing the connection", "err", err)
			s.c.Close()
		}
	}()
	s.sendTextMethod()
	s.sendCursorMode()
	s.scene = "" // always report the scene at the start of screen sharing
	s.currentScene()
	if !s.h.cfg.Secure && s.h.cfg.ForegroundElevated != nil {
		go s.watchForeground(cctx)
	}
}

// watchForeground tells the gateway while an elevated window is in the foreground (CONTROL input_blocked), because
// UIPI then silently drops everything the helper injects, wherever it is aimed (SendInput still reports success).
// It polls during screen sharing: GetForegroundWindow plus one integrity query costs microseconds, a notice within
// half a second is soon enough, and polling also sees changes no window event reports (e.g. returning from the
// secure desktop) without a message loop thread. Only changes are sent; "not blocked" is assumed at the start (the
// gateway forgets the state when sharing stops). Nothing about the window or the program is sent or logged.
func (s *session) watchForeground(ctx context.Context) {
	t := time.NewTicker(s.h.cfg.ForegroundPoll)
	defer t.Stop()
	blocked := false
	for {
		elevated, known := s.h.cfg.ForegroundElevated()
		if now := elevated && known; now != blocked && ctx.Err() == nil {
			blocked = now
			s.log.Info("elevated foreground window: injected input is blocked by the system", "blocked", blocked)
			if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: &now}); err != nil {
				s.log.Debug("cannot send input_blocked", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *session) stopCapture(reason string) {
	cp := s.cp
	s.cp = nil
	s.log.Info("released all pressed inputs", "reason", reason, "released", cp.in.ReleaseAll())
	cp.cancel()
	select {
	case <-cp.encDone:
	case <-time.After(5 * time.Second):
		s.log.Warn("timed out waiting for y2-wincap to stop")
	}
	s.clearClipboard("stopping screen sharing")
	s.log.Info("screen sharing stopped")
}

// onMeta turns a y2-wincap metadata message into IPC messages (called from the metadata reader goroutine).
func (s *session) onMeta(cp *capture, ev cursor.Event) {
	cp.cmu.Lock()
	defer cp.cmu.Unlock()
	switch v := ev.(type) {
	case cursor.Monitor:
		cp.in.SetMonitor(input.Rect{Left: v.Left, Top: v.Top, Width: v.Width, Height: v.Height})
	case cursor.Format:
		cp.fw, cp.fh = v.Width, v.Height
		w, h := video.OutputSize(v.Width, v.Height, s.h.cfg.MaxWidth)
		if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: w, Height: h, FPS: s.h.cfg.FPS, Encoder: s.h.cfg.EncoderName}); err != nil {
			s.log.Debug("cannot send video_info", "err", err)
		}
	case cursor.Shape:
		sh, err := cursor.ToIPC(v, cp.fw, cp.fh)
		if err != nil {
			if !cp.badShapes[v.ID] && len(cp.badShapes) < 1024 {
				s.log.Warn("cannot send the cursor shape (the cursor is hidden while this shape is used)", "id", v.ID, "err", err)
				cp.badShapes[v.ID] = true
			}
			return
		}
		delete(cp.badShapes, v.ID)
		if err := s.c.Send(sh); err != nil {
			s.log.Debug("cannot send the cursor shape", "err", err)
		}
	case cursor.State:
		if cp.badShapes[v.ShapeID] {
			v.Visible, v.ShapeID = false, 0
		}
		moved := v.Visible && cp.moves.Moved(v.X, v.Y, cp.fw, cp.fh)
		if err := s.c.Send(cursor.StateToIPC(v, cp.fw, cp.fh, moved)); err != nil {
			s.log.Debug("cannot send the cursor state", "err", err)
		}
	}
}
