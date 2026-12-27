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
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/indicator"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

// ClipShare is the host clipboard for clipboard sharing (clipboard.Share): the content and its owner changes.
type ClipShare interface {
	clipshare.Host
	// Watch sets the function told about owner changes from now on (nil stops). Content that is already there is not
	// reported.
	Watch(fn func(own bool, mimes []string))
}

// Encoder is a y2-wincap runner (video.Encoder).
type Encoder interface {
	Run(ctx context.Context, out func(video.Frame) error) error
	RequestKeyframe()
	ResendCursor()
	// Refresh takes the whole screen again (y2-wincap re-creates the duplication), after the display was woken up
	Refresh()
}

// defaultRefreshWaits are the waits before each Refresh after the display was woken up or the user's desktop came
// back (cumulative: 1 s and 3 s). The frame taken while the display is coming on can be black, and a still screen
// gives no new frame: on a Windows 11 VM the client stayed black until the screen changed (2026-12-20)
var defaultRefreshWaits = []time.Duration{time.Second, 2 * time.Second}

// TextClipboard is what the `clipboard` text method needs (clipboard.Win32).
type TextClipboard interface {
	WriteText(string) error
	// ClearIfOwned clears what y2-remote wrote if it is still the current content (all false: committed text only)
	ClearIfOwned(all bool) (bool, error)
}

// Config are the parts of one helper.
type Config struct {
	// Secure is the helper of the secure desktop (SYSTEM, Winlogon): the clipboard is never used, and input is accepted
	// only while the secure desktop is the input desktop (every TEXT typed as keystrokes there), or while ElevatedFront
	// reports an elevated window in front of the normal desktop (D25; TEXT as Unicode key events there)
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
	// cannot be detected (the scene is then always normal on the default desktop; the key-input field is the fallback).
	// known is false when it cannot be told at the moment. With fresh it looks now (before committed text is typed);
	// otherwise the answer may be a moment old
	PasswordFocused func(fresh bool) (password, known bool)
	// Desktop is the input desktop state (secure helper only)
	Desktop *desktop.State
	// DesktopNow reports whether the secure desktop is the input desktop at this moment (false when it cannot be told). It
	// is asked for every frame and cursor message (secure helper only; secureGate). nil: Desktop, which can be a moment old
	DesktopNow func() bool
	// ForegroundElevated reports whether the foreground window belongs to a process with a higher integrity level
	// than the helper (UIPI then drops all injected input, docs/HELPER-WINDOWS.md D9). known is false when it cannot be
	// told (no foreground window, or its process cannot be queried); that counts as not blocked. User helper only; nil
	// disables the check
	ForegroundElevated func() (elevated, known bool)
	// ForegroundPoll is how often ForegroundElevated is checked while screen sharing runs (default 500 ms)
	ForegroundPoll time.Duration
	// ElevatedFront reports whether an elevated program's window (integrity above medium) is in front of the normal
	// desktop; false while the secure desktop is the input desktop. known is false when it cannot be told (counted as
	// not elevated). Secure helper only (decision D25): while it is true, the secure helper also injects into the
	// normal desktop, which the user helper's input cannot reach then (UIPI). nil disables it
	ElevatedFront func() (elevated, known bool)
	// ElevatedPoll is how often ElevatedFront is checked while the gateway is connected (default 100 ms)
	ElevatedPoll time.Duration
	// ClipShare enables clipboard sharing of text and images (user helper only; nil: the clipboard capability is not
	// declared). Files are not shared yet (clipboard_files is not declared)
	ClipShare ClipShare
	// InputDesktopSecure reports whether the input desktop is not the user's desktop (the lock screen or a UAC
	// prompt); known is false when it cannot be told. Clipboard sharing is stopped while it is, or might be (the
	// documented rule "nothing is exchanged while the host is locked"). Checked every ForegroundPoll; nil: never
	InputDesktopSecure func() (secure, known bool)
	// ClipTick is how often stalled clipboard transfers are checked (default 1 second)
	ClipTick time.Duration
	// KeepAwake keeps the display on (and the computer awake) until ctx ends; it is run in its own goroutine for every
	// screen sharing period of the user helper (power.KeepAwake). nil: not done
	KeepAwake func(ctx context.Context)
	// WakeDisplay turns the display on if it is off, at the start of every screen sharing period of the user helper:
	// while the display is off, the screen is not captured at all and the client sees no picture (power.WakeDisplay).
	// nil: not done
	WakeDisplay func() error
	// RefreshWaits are the waits before each Encoder.Refresh after a wake or a return to the user's desktop (user
	// helper; nil: defaultRefreshWaits)
	RefreshWaits []time.Duration
	// Indicator shows the person at the computer that the screen is being shared; stop is called when that person stops
	// it, and must not block (user helper only; indicator.Open). The screen is shared only while the sign can be seen:
	// not without it, and not on after it is gone. nil: no sign (tests)
	Indicator func(stop func()) (indicator.Sign, error)
	// SignEvery and SignGrace are how often the sign is checked, and for how long it may be missing (default
	// indicator.Every and indicator.Grace)
	SignEvery, SignGrace time.Duration
	// PasteSettle is how long to wait after pasting before the next input (the target reads the clipboard
	// asynchronously)
	PasteSettle time.Duration
	// UnicodePace is the wait between characters of committed text typed as Unicode key events (the `keyevent`
	// method; input.Injector.Unicode)
	UnicodePace time.Duration
	// EncoderName, FPS and MaxWidth are reported in video_info (the parameters y2-wincap was started with)
	EncoderName string
	FPS         int
	MaxWidth    int
}

// Limits for sharing again after it was stopped at the computer: as in helper-linux.
const (
	externalCloseLimit  = 3
	externalCloseWindow = 5 * time.Minute
)

// Helper serves gateway connections one at a time.
type Helper struct {
	cfg Config
	now func() time.Time // tests replace it

	cmu    sync.Mutex
	closes []time.Time // recent stops at the computer (within externalCloseWindow)
	until  time.Time   // capture_start is refused until then (after too many)
	// owed: the connection ended while the gateway was still to be told about a stop. The next capture_start is answered
	// with capture_closed (used by Serve only, which runs once at a time)
	owed bool
}

// recordExternalClose records that sharing was stopped at the computer and reports whether that reached the limit.
func (h *Helper) recordExternalClose() (limited bool) {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	now := h.now()
	h.closes = slices.DeleteFunc(h.closes, func(t time.Time) bool { return now.Sub(t) >= externalCloseWindow })
	h.closes = append(h.closes, now)
	if len(h.closes) < externalCloseLimit {
		return false
	}
	h.until, h.closes = now.Add(externalCloseWindow), nil
	return true
}

// recreateBlocked reports whether capture_start is refused because sharing was stopped repeatedly.
func (h *Helper) recreateBlocked() bool {
	h.cmu.Lock()
	defer h.cmu.Unlock()
	return h.now().Before(h.until)
}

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
	if cfg.ElevatedPoll <= 0 {
		cfg.ElevatedPoll = 100 * time.Millisecond
	}
	if !cfg.Secure {
		cfg.ElevatedFront = nil
	}
	if cfg.ClipTick <= 0 {
		cfg.ClipTick = time.Second
	}
	if cfg.Secure {
		cfg.ClipShare = nil // the SYSTEM helper never touches the clipboard
		cfg.Indicator = nil // nor does it open windows on the secure desktop
	}
	if cfg.SignEvery <= 0 {
		cfg.SignEvery = indicator.Every
	}
	if cfg.SignGrace <= 0 {
		cfg.SignGrace = indicator.Grace
	}
	return &Helper{cfg: cfg, now: time.Now}
}

// capabilities are declared in HELLO.
func (h *Helper) capabilities() []string {
	caps := []string{ipc.CapTextInput, ipc.CapCaptureOnDemand, ipc.CapTextMethodSelect, ipc.CapCursorMetadata,
		ipc.CapSecureInput, ipc.CapInputCounts}
	if h.cfg.Secure {
		caps = append(caps, ipc.CapSecureDesktop)
	}
	if h.cfg.ClipShare != nil {
		caps = append(caps, ipc.CapClipboard) // text and images only: no clipboard_files
	}
	if h.cfg.Indicator != nil {
		caps = append(caps, ipc.CapCaptureRecreate)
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

	layout     string // host layout for secure input (CONTROL host_layout, else the detected one)
	method     string // current text method
	counts     ipc.InputCounts
	deskLocked atomic.Bool     // user helper: the input desktop is not the user's desktop, or cannot be read
	elevated   atomic.Bool     // secure helper: an elevated program's window is in front of the normal desktop (D25)
	keyField   bool            // key_source: the following KEY messages come from the key-input field (never counted)
	clipPolicy *ipc.ClipPolicy // last clip_policy from the gateway (kept across screen sharing periods)

	sceneMu     sync.Mutex         // guards the following (the desktop watcher reports scene changes too)
	scene       string             // last scene sent
	secureTyped bool               // something was typed in the current secure scene (counted once in SecureInputSends)
	clip        *clipshare.Manager // cp.clip, told about the scene
}

// capture is one screen sharing period.
type capture struct {
	in      *input.Injector
	enc     Encoder
	cancel  context.CancelFunc
	encDone chan struct{}
	clip    *clipshare.Manager // clipboard sharing (nil without ClipShare)
	watched chan struct{}      // closed when watchDesktop has ended (nil if it was not started)
	sign    indicator.Sign     // nil without Indicator
	gate    *secureGate        // secure helper: what may be sent (nil: everything)
	stopped atomic.Bool        // stopped at the computer: nothing more is sent or injected
	closed  chan struct{}      // closed at that moment (Serve then ends the period)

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
	if h.cfg.ElevatedFront != nil {
		wg.Add(1)
		go func() { defer wg.Done(); s.reportElevated(dctx) }()
	}
	defer func() {
		if s.cp != nil && s.stopCapture("ipc_disconnect") {
			s.closeReason() // counted now, told later
			h.owed = true
		}
	}()
	type received struct {
		m   ipc.Message
		err error
	}
	msgs := make(chan received)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			m, err := c.Recv()
			select {
			case msgs <- received{m, err}:
			case <-dctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	defer c.Close() // ends Recv, before waiting for the goroutines
	for {
		var closed chan struct{}
		if s.cp != nil {
			closed = s.cp.closed
		}
		select {
		case <-ctx.Done():
			return nil
		case <-closed:
			s.endCapture("stopped at the computer")
		case r := <-msgs:
			if r.err != nil {
				if ctx.Err() == nil && !ipc.IsClosed(r.err) && !errors.Is(r.err, io.EOF) {
					log.Error("received an invalid message; disconnecting", "err", r.err)
				}
				return nil
			}
			s.handle(ctx, r.m)
		}
	}
}

// stopHere stops sharing at once because the person at the computer wants that, or because the sign is gone: no more
// video, clipboard or input. Serve does the rest. It does not block, and may be called more than once.
func (cp *capture) stopHere() {
	if cp.stopped.CompareAndSwap(false, true) {
		cp.cancel()
		close(cp.closed)
	}
}

// endCapture ends the sharing period. If it was stopped at the computer, the gateway is told, whatever ended the period
// (its capture_stop can arrive at the same moment): it then shares again only when someone asks for it on a device
// ("Reconnect").
func (s *session) endCapture(reason string) {
	if s.stopCapture(reason) {
		s.sendClosed(s.closeReason())
	}
}

// closeReason counts a stop at the computer and returns the reason for capture_closed.
func (s *session) closeReason() string {
	if !s.h.recordExternalClose() {
		return ipc.CaptureClosedExternal
	}
	s.log.Warn("screen sharing was stopped at the computer repeatedly; not sharing for a while", "window", externalCloseWindow.String())
	return ipc.CaptureClosedRepeated
}

// sendClosed tells the gateway about a stop. If that fails, the connection is gone: it is told at the next
// capture_start.
func (s *session) sendClosed(reason string) {
	err := s.c.Send(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: reason})
	s.h.owed = err != nil
	if err != nil {
		s.log.Debug("cannot send capture_closed", "err", err)
	}
}

// refuseStart answers a capture_start within the limit of stops. A refusal that cannot be sent is not kept: it is no
// stop, and the next capture_start is refused again as long as the limit lasts.
func (s *session) refuseStart() {
	if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedRepeated}); err != nil {
		s.log.Debug("cannot send capture_closed", "err", err)
		return
	}
	s.h.owed = false // a stop that was still to be told is told with it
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

// reportElevated sends CONTROL elevated_front after every change of ElevatedFront (secure helper, decision D25), while
// the gateway is connected: the gateway sends input here while it is true. Polling, like watchForeground: one
// foreground query costs microseconds. Nothing about the window or the program is sent, and the changes are not
// logged (like the desktop switches, D23). "Not elevated" is assumed at the start.
func (s *session) reportElevated(ctx context.Context) {
	t := time.NewTicker(s.h.cfg.ElevatedPoll)
	defer t.Stop()
	for {
		elevated, known := s.h.cfg.ElevatedFront()
		if now := elevated && known; now != s.elevated.Load() && ctx.Err() == nil {
			s.elevated.Store(now)
			if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlElevatedFront, Active: &now}); err != nil {
				s.log.Debug("cannot send elevated_front", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// secureDesktopActive reports whether the secure helper's desktop is the input desktop.
func (s *session) secureDesktopActive() bool {
	if s.h.cfg.Desktop == nil {
		return false
	}
	v, known := s.h.cfg.Desktop.Get()
	return v && known
}

func (s *session) handle(ctx context.Context, m ipc.Message) {
	switch v := m.(type) {
	case *ipc.Control:
		s.control(ctx, v)
		return
	case *ipc.ClipControl:
		if v.Kind == ipc.ClipPolicyKind {
			p := *v.Policy
			s.clipPolicy = &p
		}
		if s.cp != nil && s.cp.clip != nil && !s.cp.stopped.Load() {
			s.cp.clip.HandleControl(v)
		}
		return
	case *ipc.ClipData:
		if s.cp != nil && s.cp.clip != nil && !s.cp.stopped.Load() {
			s.cp.clip.HandleData(v)
		}
		return
	}
	if s.cp == nil || s.cp.stopped.Load() {
		s.log.Debug("dropped input because the screen is not shared", "type", fmt.Sprintf("%T", m))
		return
	}
	if s.h.cfg.Secure && !s.secureDesktopActive() && !s.elevated.Load() && !s.release(m) {
		// The SYSTEM helper injects into the normal desktop only while an elevated program's window is in front
		// (docs/HELPER-WINDOWS.md D6, D25); its sender checks that again right before each injection. Releases still
		// go out: input that moves the foreground away from the elevated window (Win+R, Alt+Tab, a click on the
		// taskbar) is followed by the releases of its keys and buttons, which must not stay down
		if t, ok := m.(*ipc.Text); ok {
			s.logElevatedText("dropped (no elevated window in front)", t, "", nil)
		}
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
		scene, _ := s.currentScene(false)
		if v.Down && s.lockedForUser() {
			return // see lockedForUser (key releases still go out, so that nothing stays pressed)
		}
		if scene == ipc.SceneNormal && !s.keyField {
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
		level := slog.LevelWarn
		if errors.Is(err, input.ErrNotNow) || s.lockedForUser() {
			level = slog.LevelDebug // it tells when the desktop or the window in front changed (see control)
		}
		s.log.Log(ctx, level, "input injection failed", "type", fmt.Sprintf("%T", m), "err", err)
	}
}

// lockedForUser reports whether this is the user helper and the input desktop is not the user's desktop (the lock
// screen or a UAC prompt, or it cannot be read). Nothing it injects reaches that desktop, and typing must not go on
// into the user's applications if the desktop switches back in the middle (a password typed for the lock screen), so
// key presses and committed text are dropped then.
func (s *session) lockedForUser() bool { return !s.h.cfg.Secure && s.deskLocked.Load() }

// release reports whether m only releases keys or buttons (a key release, or buttons that are all down already).
func (s *session) release(m ipc.Message) bool {
	switch v := m.(type) {
	case *ipc.Key:
		return !v.Down
	case *ipc.Button:
		return s.cp.in.ReleasesOnly(v.Buttons)
	}
	return false
}

// currentScene decides the scene at the time of injection and tells the gateway when it changed (before the input is
// handled, so the client's HUD and the gateway's counting follow the decision). It is also called by the desktop
// watcher, so the scene state is guarded by sceneMu. fresh: see Config.PasswordFocused.
//
// unsure: the focus may be in a password field. The scene is unknown once that lasts; a program that is slow to answer
// for once does not change it.
func (s *session) currentScene(fresh bool) (scene string, unsure bool) {
	s.sceneMu.Lock()
	defer s.sceneMu.Unlock()
	return s.currentSceneLocked(fresh)
}

func (s *session) currentSceneLocked(fresh bool) (scene string, unsure bool) {
	scene = ipc.SceneNormal
	switch {
	case s.h.cfg.Secure && (s.secureDesktopActive() || !s.elevated.Load()):
		scene = ipc.SceneLocked
	case s.h.cfg.Secure:
		// an elevated window on the normal desktop (D25): committed text is typed as Unicode key events, as the user
		// helper does (decision E2 of 2026-12-21); password fields there are not detected (no UI Automation here)
	case s.deskLocked.Load():
		// the user helper sees the lock screen only as "another desktop" (a UAC prompt looks the same); the client
		// says that input cannot be sent there (no secure_desktop capability)
		scene = ipc.SceneLocked
	case s.h.cfg.PasswordFocused != nil:
		fresh = fresh || s.scene == ipc.SceneLocked // nobody looked meanwhile
		password, known := s.h.cfg.PasswordFocused(fresh)
		unsure = !known
		if password {
			scene = ipc.ScenePassword
		} else if unsure && !(fresh && s.scene == ipc.SceneNormal) {
			scene = ipc.SceneUnknown
		}
	}
	if scene != s.scene {
		s.scene = scene
		s.secureTyped = false
		if s.clip != nil {
			// nothing new is exchanged through the clipboard outside the normal scene; the lock screen also ends what
			// is running (docs/CLIPBOARD.md section 5)
			s.clip.SetScene(scene != ipc.SceneNormal, scene == ipc.SceneLocked)
		}
		if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: scene}); err != nil {
			s.log.Debug("cannot send input_scene", "err", err)
		}
	}
	return scene, unsure
}

// text enters committed text. In secure scenes it is typed as keystrokes on the host's layout and nothing about it is
// logged or counted except SecureInputSends (the secure helper on the normal desktop logs the path and the number of
// characters, see logElevatedText).
// logElevatedText logs what the secure helper did with committed text while the normal desktop is the input desktop
// (an elevated window in front, D25): one line per TEXT with the path taken, the scene, the number of characters and
// the error, never the text. Nothing is logged on the secure desktop (the lock screen or a UAC prompt), where the
// number of characters would be the length of a password. Added to find why committed text did not reach elevated
// windows (2026-12-21); unlike the rest of D25 it does tell when text was sent to an elevated window.
func (s *session) logElevatedText(path string, t *ipc.Text, scene string, err error) {
	if !s.h.cfg.Secure || s.secureDesktopActive() {
		return
	}
	args := []any{"path", path, "seq", t.N, "chars", utf8.RuneCountInString(t.Text)}
	if scene != "" {
		args = append(args, "scene", scene)
	}
	if err != nil {
		args = append(args, "err", err)
	}
	s.log.Debug("secure helper committed text", args...)
}

func (s *session) text(t *ipc.Text) error {
	scene, unsure := s.currentScene(true)
	if s.lockedForUser() {
		return nil // see lockedForUser
	} else if scene != ipc.SceneNormal && !unsure {
		err := s.cp.in.TypeSecure(t.Text, s.lookup())
		s.logElevatedText("typed as keystrokes (secure scene)", t, scene, err)
		if input.IsUntypeable(err) {
			if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlSecureInputRefused}); err != nil {
				s.log.Debug("cannot send secure_input_refused", "err", err)
			}
			return nil
		}
		if err != nil {
			return err
		}
		s.sceneMu.Lock()
		first := !s.secureTyped
		s.secureTyped = true
		s.sceneMu.Unlock()
		if first {
			s.counts.SecureInputSends++
		}
		return nil
	}
	if unsure {
		// It may be a password: never through the clipboard, and nothing is logged or counted. Not as keystrokes either,
		// which would refuse text for all the ordinary fields that cannot be told
		return s.cp.in.Unicode(t.Text, s.h.cfg.UnicodePace, func() bool { return s.lockedForUser() || s.cp.stopped.Load() })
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
		// typing stops if the input desktop changes on the way (see lockedForUser; the secure helper never types
		// Unicode on the secure desktop, and its sender refuses it there too)
		stop := func() bool {
			return s.lockedForUser() || s.cp.stopped.Load() || (s.h.cfg.Secure && s.secureDesktopActive())
		}
		err := s.cp.in.Unicode(t.Text, s.h.cfg.UnicodePace, stop)
		s.logElevatedText("unicode key events", t, ipc.SceneNormal, err)
		if err != nil {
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

// control handles a CONTROL. The gateway also starts and stops sharing and releases what is held when it switches
// between the two helpers, so what is logged about these is at Debug: the event log can be read by the other users of
// the machine, and it would tell when the screen was locked or a UAC prompt was open. The gateway's log has the clients.
func (s *session) control(ctx context.Context, v *ipc.Control) {
	switch v.Kind {
	case ipc.CtrlCaptureStart:
		if s.cp == nil {
			s.log.Debug("screen sharing start requested")
			if s.h.recreateBlocked() {
				s.log.Warn("screen sharing start refused (it was stopped at the computer repeatedly)")
				s.refuseStart()
				return
			}
			if s.h.owed {
				// Not repeated, even if it was when it happened: the limit is over by now
				s.log.Debug("screen sharing was stopped at the computer when the last connection ended")
				s.sendClosed(ipc.CaptureClosedExternal)
				return
			}
			s.startCapture(ctx)
		}
	case ipc.CtrlCaptureStop:
		if s.cp != nil {
			s.log.Debug("screen sharing stop requested")
			s.endCapture("capture_stop")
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
		// the gateway sends it again at every start of sharing
		if v.Layout != s.layout {
			s.log.Info("host layout for secure input set by the gateway", "layout", v.Layout)
		}
		s.layout = v.Layout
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
			s.log.Debug("received release_all", "released", s.cp.in.ReleaseAll())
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
		s.clearClipboard("switched away from the clipboard method", false)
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

// clearClipboard clears what y2-remote wrote on the clipboard, if it is still the current content (D12). With all
// false only committed text (the clipboard text method) is cleared; with all, content from clipboard sharing too.
func (s *session) clearClipboard(why string, all bool) {
	if s.h.cfg.Clipboard == nil {
		return
	}
	cleared, err := s.h.cfg.Clipboard.ClearIfOwned(all)
	switch {
	case err != nil:
		s.log.Warn("cannot clear the clipboard content written by y2-remote", "when", why, "err", err)
	case cleared:
		s.log.Debug("cleared the clipboard content written by y2-remote", "when", why)
	}
}

// refreshLater asks the encoder to take the whole screen again after each wait (until ctx ends).
func refreshLater(ctx context.Context, enc Encoder, waits []time.Duration) {
	if waits == nil {
		waits = defaultRefreshWaits
	}
	for _, d := range waits {
		t := time.NewTimer(d)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		enc.Refresh()
	}
}

func (s *session) startCapture(ctx context.Context) {
	cp := &capture{in: input.New(s.h.cfg.Sender, s.log), encDone: make(chan struct{}), badShapes: map[uint32]bool{},
		closed: make(chan struct{})}
	if s.h.cfg.Secure {
		cp.in.SetReleaseUnheld(true) // see Injector.SetReleaseUnheld (D25)
	}
	cp.enc = s.h.cfg.NewEncoder(func(ev cursor.Event) { s.onMeta(cp, ev) })
	if s.h.cfg.Secure {
		secure := s.h.cfg.DesktopNow
		if secure == nil {
			secure = s.secureDesktopActive
		}
		cp.gate = newSecureGate(secure, gateSettle, func() {
			cp.enc.Refresh()
			cp.enc.RequestKeyframe()
			cp.enc.ResendCursor()
		})
	}
	cctx, cancel := context.WithCancel(ctx)
	cp.cancel = cancel
	if s.h.cfg.Indicator != nil {
		sign, err := s.h.cfg.Indicator(func() {
			cp.stopHere() // before the log, which could block
			// not at Info: other users can read the event log
			s.log.Debug("screen sharing was stopped with the button at the computer")
		})
		// On the lock screen it cannot be seen yet: Watch shows it when the user's desktop is back
		if err == nil {
			if _, err = sign.Check(); err != nil && s.desktopLocked() {
				err = nil
			}
			if err != nil {
				sign.Close()
			}
		}
		if err != nil {
			// The person at the computer could not know about it: the screen is not shared
			cancel()
			s.log.Error("cannot show that the screen is being shared; not sharing it", "err", err)
			s.sendClosed(s.closeReason())
			return
		}
		cp.sign = sign
	}
	s.cp = cp
	s.keyField = false // key_source starts as direct in every screen sharing period
	if !s.h.cfg.Secure {
		// before y2-wincap starts, so that its first frames are not waiting for a screen that is off
		if s.h.cfg.KeepAwake != nil {
			go s.h.cfg.KeepAwake(cctx)
		}
		// not on the lock screen or a UAC prompt: the user helper's input does not reach it (access denied)
		if s.h.cfg.WakeDisplay != nil && !s.desktopLocked() {
			if err := s.h.cfg.WakeDisplay(); err != nil {
				s.log.Warn("cannot wake the display", "err", err)
			} else {
				go refreshLater(cctx, cp.enc, s.h.cfg.RefreshWaits)
			}
		}
	}
	go func() {
		defer close(cp.encDone)
		err := cp.enc.Run(cctx, func(f video.Frame) error {
			if cp.stopped.Load() || cp.gate != nil && !cp.gate.video(f.Keyframe) {
				return nil
			}
			return s.c.Send(&ipc.VideoFrame{PTSMicros: f.PTSMicro, Keyframe: f.Keyframe, Data: f.Data})
		})
		if err != nil && cctx.Err() == nil {
			// Do not continue while video cannot be sent: close the connection; the gateway reconnects and sends
			// capture_start again
			s.log.Warn("video output stopped; closing the connection", "err", err)
			if s.c.Remote().Has(ipc.CapNoPicture) { // an older gateway does not know the message
				if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: ipc.NoPictureFailed}); err != nil {
					s.log.Debug("cannot send no_picture", "err", err)
				}
			}
			s.c.Close()
		}
	}()
	s.sendTextMethod()
	s.sendCursorMode()
	locked := s.desktopLocked()
	s.deskLocked.Store(locked)
	if cp.sign != nil {
		go func() {
			if err := indicator.Watch(cctx, cp.sign, s.desktopLocked, s.h.cfg.SignEvery, s.h.cfg.SignGrace); err != nil {
				cp.stopHere() // before the log, which could block
				s.log.Error("the sign that the screen is being shared cannot be seen any more; stopping", "err", err)
			}
		}()
	}
	if cs := s.h.cfg.ClipShare; cs != nil {
		send := func(m ipc.Message) error {
			if cp.stopped.Load() {
				return nil // stopped at the computer: what is copied now is not announced any more
			}
			return s.c.Send(m)
		}
		cp.clip = &clipshare.Manager{Host: cs, Send: send, Log: s.log}
	}
	s.sceneMu.Lock()
	s.secureTyped = false
	s.scene = "" // always report the scene at the start of screen sharing
	s.clip = cp.clip
	s.currentSceneLocked(true)
	s.sceneMu.Unlock()
	if !s.h.cfg.Secure && s.h.cfg.ForegroundElevated != nil {
		go s.watchForeground(cctx)
	}
	if cp.clip != nil {
		if s.clipPolicy != nil {
			cp.clip.SetPolicy(s.clipPolicy)
		}
		s.h.cfg.ClipShare.Watch(cp.clip.OwnerChanged)
	}
	if !s.h.cfg.Secure && (s.h.cfg.InputDesktopSecure != nil || s.h.cfg.PasswordFocused != nil || cp.clip != nil) {
		cp.watched = make(chan struct{})
		go s.watchDesktop(cctx, cp, locked)
	}
}

// desktopLocked reports, for the user helper, whether the input desktop is not the user's desktop, or that cannot be
// told (both count as locked).
func (s *session) desktopLocked() bool {
	if s.h.cfg.Secure || s.h.cfg.InputDesktopSecure == nil {
		return false
	}
	secure, known := s.h.cfg.InputDesktopSecure()
	return secure || !known
}

// watchDesktop follows the input desktop for the user helper during one screen sharing period and checks clipboard
// transfers for stalls. While the lock screen or a UAC prompt is the input desktop (or that cannot be told), the scene
// is reported as locked (the client says that input cannot be sent there), key presses and committed text are dropped,
// and nothing is exchanged through the clipboard: running transfers are aborted (docs/CLIPBOARD.md section 5). It also
// reports when a password field gets or loses the focus without input from the client. Nothing about it is logged.
func (s *session) watchDesktop(ctx context.Context, cp *capture, locked bool) {
	defer close(cp.watched)
	poll := time.NewTicker(s.h.cfg.ForegroundPoll)
	defer poll.Stop()
	tick := time.NewTicker(s.h.cfg.ClipTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if cp.clip != nil {
				cp.clip.Tick()
			}
		case <-poll.C:
			now := s.desktopLocked()
			s.deskLocked.Store(now)
			s.currentScene(false)
			if locked && !now {
				// back from the lock screen or a UAC prompt: y2-wincap may still hold the picture taken while the
				// other desktop was in front (on a Windows 11 VM it stayed black after unlocking, 2026-12-20)
				go refreshLater(ctx, cp.enc, s.h.cfg.RefreshWaits)
			}
			locked = now
		}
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
			// not at Info: other users can read the event log
			s.log.Debug("elevated foreground window: injected input is blocked by the system", "blocked", blocked)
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

// stopCapture ends the sharing period and reports whether it was stopped at the computer (also while it was ending: the
// button is there until the end).
func (s *session) stopCapture(reason string) (stoppedHere bool) {
	cp := s.cp
	s.cp = nil
	s.log.Debug("released all pressed inputs", "reason", reason, "released", cp.in.ReleaseAll())
	cp.cancel()
	select {
	case <-cp.encDone:
	case <-time.After(5 * time.Second):
		s.log.Warn("timed out waiting for y2-wincap to stop")
	}
	if cp.watched != nil {
		<-cp.watched
	}
	if cp.clip != nil {
		s.sceneMu.Lock()
		s.clip = nil
		s.sceneMu.Unlock()
		s.h.cfg.ClipShare.Watch(nil)
		cp.clip.Close()
	}
	if cp.sign != nil {
		cp.sign.Close() // last: the sign stays until nothing is shared any more
	}
	stoppedHere = cp.stopped.Load()
	s.clearClipboard("stopping screen sharing", true)
	s.log.Debug("screen sharing stopped")
	return stoppedHere
}

// onMeta turns a y2-wincap metadata message into IPC messages (called from the metadata reader goroutine).
func (s *session) onMeta(cp *capture, ev cursor.Event) {
	cp.cmu.Lock()
	defer cp.cmu.Unlock()
	switch v := ev.(type) {
	case cursor.Monitor:
		if cp.gate != nil {
			cp.gate.cursor() // y2-wincap opened the desktop in front again: noticed also if no picture follows before the next switch
		}
		cp.in.SetMonitor(input.Rect{Left: v.Left, Top: v.Top, Width: v.Width, Height: v.Height})
	case cursor.Format:
		cp.fw, cp.fh = v.Width, v.Height
		w, h := video.OutputSize(v.Width, v.Height, s.h.cfg.MaxWidth)
		if err := s.c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: w, Height: h, FPS: s.h.cfg.FPS, Encoder: s.h.cfg.EncoderName}); err != nil {
			s.log.Debug("cannot send video_info", "err", err)
		}
	case cursor.Shape:
		if cp.gate != nil && !cp.gate.cursor() {
			return
		}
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
		if cp.gate != nil && !cp.gate.cursor() {
			return
		}
		if err := s.c.Send(cursor.StateToIPC(v, cp.fw, cp.fh, moved)); err != nil {
			s.log.Debug("cannot send the cursor state", "err", err)
		}
	}
}
