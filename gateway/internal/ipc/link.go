// Package ipc manages the gateway side of the helper connection (reconnecting, keeping the HELLO, throttling
// keyframe requests). The codec itself lives in the shared module github.com/jyz002xyz/y2-remote/ipc.
package ipc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// keyframeInterval is the minimum interval between keyframe requests, so a burst of PLIs does not stall the encoder.
const keyframeInterval = 500 * time.Millisecond

// Limits on the messages of a helper, far above what one sends: state changes, one or two for each committed text, some
// for each clipboard transfer (not its contents), and each new cursor shape. Most of them cause a log line or a message
// to the client. Cursor states come with the frames, and at most the newest in 33 ms goes to the client.
const (
	cursorRate  = 1000 // CURSOR_STATE, per second
	cursorBurst = 5000

	controlRate  = 200 // per second
	controlBurst = 1000
)

// Status is the helper's connection state.
type Status struct {
	Connected bool
	Hello     proto.Hello
}

// Handlers receive what arrives from the helper. All are called in order from the Link's receive goroutine.
type Handlers struct {
	OnVideo   func(*proto.VideoFrame)
	OnSound   func(*proto.AudioFrame) // sent only by helpers with sound; added 2026-12-27
	OnControl func(*proto.Control)
	OnStatus  func(Status)
	// Cursor shape and state (sent only by helpers with cursor_metadata; added 2026-12-15)
	OnCursorShape func(*proto.CursorShape)
	OnCursorState func(*proto.CursorState)
	// Clipboard sharing (sent only by helpers with clipboard; added 2026-12-19)
	OnClipControl func(*proto.ClipControl)
	OnClipData    func(*proto.ClipData)
	// OnCaptureStart is called after capture_start was sent (the helper then gets its per-capture settings)
	OnCaptureStart func()
}

// Link maintains the connection to the helper.
type Link struct {
	path string
	h    Handlers
	log  *slog.Logger

	mu          sync.Mutex
	conn        *proto.Conn
	lastKFReq   time.Time
	pendingKF   bool
	statusCache Status

	// stopping indicates that the gateway has started shutting down. A helper disconnect during shutdown is not
	// treated as an error
	stopping atomic.Bool

	// Screen capture (only for helpers with capture_on_demand). wantCapture is what the gateway wants (whether
	// there are clients); sentCapture is the state last sent on the current connection
	wantCapture bool
	sentCapture bool
	// askAgain sends the next capture_start even if sentCapture is already true (AskAgain)
	askAgain bool
	// quietCapture logs the next capture start or stop at Debug (setCapture)
	quietCapture bool
	// wantScreen is the size of the host's screen that the client asked for (zero: the usual one), sentScreen the one
	// last sent on the current connection (fit_screen helpers only)
	wantScreen, sentScreen [2]int

	// keyMu orders KEY messages with the CONTROL key_source before them and with capture_start (taken before mu).
	// keySource is the source last sent on the current connection (input_counts helpers only); a new connection and
	// capture_start reset it to direct, as the helper does.
	keyMu     sync.Mutex
	keySource string
}

// SetCapture sets whether screen capture is wanted (whether there are clients). If the helper declared
// capture_on_demand, it sends capture_start / capture_stop when the state changes. When the helper reconnects,
// capture_start is sent again if the wanted state is true.
func (l *Link) SetCapture(want bool) {
	l.setCapture(want, false)
}

// setCapture is SetCapture; quiet logs the start or stop at Debug (a Pair switching between its helpers: the switch
// would tell when the host was locked).
func (l *Link) setCapture(want, quiet bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.wantCapture = want
	l.quietCapture = quiet
	l.mu.Unlock()
	l.syncCapture()
}

// AskAgain makes the next SetCapture(true) send capture_start again although the last one was not taken back: the helper
// may have failed to start capturing. Nothing is sent now. SetCapture(false) still sends capture_stop, because the helper
// may be capturing after all.
func (l *Link) AskAgain() {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.askAgain = true
	l.mu.Unlock()
}

// SetScreen sets the size of the host's screen that the client wants (0 x 0: the usual one). The helper is told before
// the next capture_start, or now if it is capturing. Between a chosen and the usual size, it has to start again.
func (l *Link) SetScreen(w, h int) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.wantScreen = [2]int{w, h}
	c := l.conn
	if c == nil || !c.Remote().Has(proto.CapFitScreen) || !l.sentCapture || l.sentScreen == l.wantScreen {
		l.mu.Unlock()
		return
	}
	if (l.sentScreen == [2]int{}) == (l.wantScreen == [2]int{}) {
		l.sendScreen(c)
		l.mu.Unlock()
		return
	}
	if err := c.Send(&proto.Control{Kind: proto.CtrlCaptureStop}); err != nil {
		l.log.Warn("cannot send screen capture start/stop", "type", proto.CtrlCaptureStop, "err", err)
	}
	l.sentCapture = false
	l.mu.Unlock()
	l.syncCapture() // starts again only if a client still wants it
}

// sendScreen sends set_screen if the helper does not know the wanted size yet (call with mu held).
func (l *Link) sendScreen(c *proto.Conn) {
	if !c.Remote().Has(proto.CapFitScreen) || l.sentScreen == l.wantScreen {
		return
	}
	if err := c.Send(&proto.Control{Kind: proto.CtrlSetScreen, Width: l.wantScreen[0], Height: l.wantScreen[1]}); err != nil {
		l.log.Warn("cannot send the size of the screen", "err", err)
		return
	}
	l.sentScreen = l.wantScreen
}

// syncCapture brings the state sent on the current connection in line with the wanted state.
func (l *Link) syncCapture() {
	l.keyMu.Lock()
	defer l.keyMu.Unlock()
	l.mu.Lock()
	c := l.conn
	want := l.wantCapture
	if c == nil || !c.Remote().Has(proto.CapCaptureOnDemand) || (l.sentCapture == want && !(want && l.askAgain)) {
		l.mu.Unlock()
		return
	}
	quiet := l.quietCapture
	l.sentCapture = want
	l.askAgain = false
	if want {
		l.keySource = proto.KeySourceDirect
	}
	kind := proto.CtrlCaptureStop
	if want {
		kind = proto.CtrlCaptureStart
		l.sendScreen(c)
	}
	// Send while holding mu so start and stop cannot be reordered (Send has a write deadline)
	err := c.Send(&proto.Control{Kind: kind})
	l.mu.Unlock()
	if err != nil {
		l.log.Warn("cannot send screen capture start/stop", "type", kind, "err", err)
		return
	}
	info := l.log.Info
	if quiet {
		info = l.log.Debug
	}
	info("asked the helper to "+map[bool]string{true: "start", false: "stop"}[want]+" screen capture", "type", kind)
	if want && l.h.OnCaptureStart != nil {
		l.h.OnCaptureStart()
	}
}

// NewLink creates a Link that connects to the helper at path. Run starts connecting.
func NewLink(path string, h Handlers, log *slog.Logger) *Link {
	return &Link{path: path, h: h, log: log}
}

// BeginShutdown tells the Link that the gateway has started shutting down.
// After this, helper disconnects (such as a connection reset when the helper exits first) are logged at INFO
// rather than ERROR. Does nothing if the receiver is nil (test servers without a helper connection).
func (l *Link) BeginShutdown() {
	if l == nil {
		return
	}
	l.stopping.Store(true)
}

// Status returns the current helper state.
func (l *Link) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statusCache
}

// Waits between connection attempts (variables for tests). A failed attempt doubles the wait: up to retryDialMax
// while the helper cannot be reached (it is usually restarting, so it is found again quickly), up to retryMax after a
// failed handshake or a connection that ended within stableAfter of the handshake. The second kind repeats without
// end when something accepts the connection but no working helper is behind it (a socket-activated ssh to a guest
// whose helper is not running, a helper that fails right after HELLO), and each round would cost a process start, a
// status change for the clients and log lines.
var (
	retryMin     = 200 * time.Millisecond
	retryDialMax = 2 * time.Second
	retryMax     = 30 * time.Second
	stableAfter  = 10 * time.Second
)

// retryState is the current run of failed attempts. A failure is logged at its own level when it is the first of the
// run or of another kind than the last one logged that way (the message: for example the helper's pipe was missing
// and is now there but its server is refused); repeats go to Debug, and the end of the run is logged once. The error
// text alone does not count as a change: it varies for the same cause (EOF or a reset connection).
type retryState struct {
	wait     time.Duration
	failures int
	last     string // message of the last failure logged at its own level
}

// failed records a failed attempt, logs it (see retryState) and returns the wait before the next attempt.
func (l *Link) failed(r *retryState, max time.Duration, level slog.Level, msg string, args ...any) time.Duration {
	if r.failures == 0 || msg != r.last {
		l.log.Log(context.Background(), level, msg, append(args, "failures", r.failures+1)...)
		r.last = msg
	} else {
		l.log.Debug(msg, append(args, "failures", r.failures+1)...)
	}
	r.failures++
	switch {
	case r.wait < retryMin:
		r.wait = retryMin
	case r.wait < max:
		r.wait = min(2*r.wait, max)
	}
	return r.wait
}

// Run connects and reconnects repeatedly until ctx is done.
func (l *Link) Run(ctx context.Context) {
	var r retryState
	for ctx.Err() == nil {
		var wait time.Duration
		nc, err := proto.DialHelper(l.path) // Unix socket, or the helper's named pipe on Windows
		if err != nil && proto.IsPeerRejected(err) {
			// the endpoint exists but is not the helper (another account may have taken its name): Warn, as it does not
			// go away by itself
			wait = l.failed(&r, retryDialMax, slog.LevelWarn, "the helper's endpoint is not the expected process; retrying", "socket", l.path, "err", err)
		} else if err != nil {
			wait = l.failed(&r, retryDialMax, slog.LevelInfo, "cannot connect to the helper; retrying", "socket", l.path, "err", err)
		} else if c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleGateway, Capabilities: []string{proto.CapNoPicture, proto.CapNoLock}}, 3*time.Second); err != nil {
			nc.Close()
			wait = l.failed(&r, retryMax, slog.LevelError, "handshake with the helper failed; retrying", "err", err)
		} else {
			start := time.Now()
			l.serve(ctx, c, r.failures > 0)
			if ctx.Err() != nil {
				return
			}
			if time.Since(start) >= stableAfter {
				if r.failures > 0 {
					l.log.Info("the helper connection is working again", "failed_attempts", r.failures)
				}
				r = retryState{}
				continue
			}
			wait = l.failed(&r, retryMax, slog.LevelWarn, "the helper connection ended soon after it was made; retrying with longer waits")
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// serve handles one connection. quiet (during a run of failed attempts) logs its start and end at Debug.
func (l *Link) serve(ctx context.Context, c *proto.Conn, quiet bool) {
	remote := c.Remote()
	info := l.log.Info
	if quiet {
		info = l.log.Debug
	}
	info("connected to the helper", "platform", remote.Platform, "capabilities", remote.Capabilities)
	l.mu.Lock()
	l.conn = c
	l.sentCapture = false
	l.sentScreen = [2]int{}
	l.askAgain = false
	l.keySource = proto.KeySourceDirect
	l.statusCache = Status{Connected: true, Hello: remote}
	l.mu.Unlock()
	l.notify()
	l.syncCapture()

	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	controls, cursors := ratelimit.New(controlRate, controlBurst), ratelimit.New(cursorRate, cursorBurst)
	tooMany := func(m proto.Message) bool {
		switch m.(type) {
		case *proto.Control, *proto.ClipControl, *proto.CursorShape:
			return !controls.Allow()
		case *proto.CursorState:
			return !cursors.Allow()
		}
		return false
	}
recv:
	for {
		m, err := c.Recv()
		if err != nil {
			switch {
			case ctx.Err() != nil || l.stopping.Load():
				l.log.Info("helper connection closed while the gateway was stopping", "err", err)
			case errors.Is(err, io.EOF) || proto.IsClosed(err):
				info("helper connection closed")
			case quiet:
				l.log.Debug("invalid message from the helper; disconnecting", "err", err)
			default:
				l.log.Error("invalid message from the helper; disconnecting", "err", err)
			}
			break recv
		}
		if tooMany(m) {
			l.log.Error("too many messages from the helper; disconnecting")
			break recv
		}
		switch v := m.(type) {
		case *proto.VideoFrame:
			if l.h.OnVideo != nil {
				l.h.OnVideo(v)
			}
		case *proto.AudioFrame:
			if l.h.OnSound != nil && remote.Has(proto.CapSound) {
				l.h.OnSound(v)
			}
		case *proto.Control:
			if l.h.OnControl != nil {
				l.h.OnControl(v)
			}
		case *proto.CursorShape:
			if l.h.OnCursorShape != nil {
				l.h.OnCursorShape(v)
			}
		case *proto.CursorState:
			if l.h.OnCursorState != nil {
				l.h.OnCursorState(v)
			}
		case *proto.ClipControl:
			if l.h.OnClipControl != nil && remote.Has(proto.CapClipboard) {
				l.h.OnClipControl(v)
			}
		case *proto.ClipData:
			if l.h.OnClipData != nil && remote.Has(proto.CapClipboard) {
				l.h.OnClipData(v)
			}
		}
	}

	c.Close()
	l.mu.Lock()
	l.conn = nil
	l.statusCache = Status{}
	l.mu.Unlock()
	l.notify()
}

func (l *Link) notify() {
	if l.h.OnStatus != nil {
		l.h.OnStatus(l.Status())
	}
}

// ErrNotConnected is the send error when the helper is not connected.
var ErrNotConnected = errors.New("not connected to the helper")

// ErrNoTextInput is the error when trying to send TEXT to a helper without the text_input capability.
var ErrNoTextInput = errors.New("the helper does not support text_input")

var ErrNoTextMethodSelect = errors.New("the helper does not support text_method_select")

var ErrNoCursorMetadata = errors.New("the helper does not support cursor_metadata")

// Errors when sending a message the helper did not declare the capability for (added 2026-12-19)
var (
	ErrNoClipboard   = errors.New("the helper does not support clipboard")
	ErrNoSecureInput = errors.New("the helper does not support secure_input")
	ErrNoInputCounts = errors.New("the helper does not support input_counts")
	ErrNoSound       = errors.New("the helper does not support sound")
	ErrNoTextField   = errors.New("the helper does not support text_field")
)

// capabilityFor checks the capability needed to send m to a helper that sent hello.
func capabilityFor(m proto.Message, hello proto.Hello) error {
	switch v := m.(type) {
	case *proto.ClipControl, *proto.ClipData:
		if !hello.Has(proto.CapClipboard) {
			return ErrNoClipboard
		}
	case *proto.Control:
		if v.Kind == proto.CtrlHostLayout && !hello.Has(proto.CapSecureInput) {
			return ErrNoSecureInput
		}
		if (v.Kind == proto.CtrlInputCountsRequest || v.Kind == proto.CtrlKeySource) && !hello.Has(proto.CapInputCounts) {
			return ErrNoInputCounts
		}
		if v.Kind == proto.CtrlSetSound && !hello.Has(proto.CapSound) {
			return ErrNoSound
		}
		if v.Kind == proto.CtrlWatchField && !hello.Has(proto.CapTextField) {
			return ErrNoTextField
		}
	}
	return nil
}

// Send sends a message to the helper.
func (l *Link) Send(m proto.Message) error {
	l.mu.Lock()
	c := l.conn
	l.mu.Unlock()
	if c == nil {
		return ErrNotConnected
	}
	if _, isText := m.(*proto.Text); isText && !c.Remote().Has(proto.CapTextInput) {
		return ErrNoTextInput
	}
	if ctl, ok := m.(*proto.Control); ok && ctl.Kind == proto.CtrlSetTextMethod && !c.Remote().Has(proto.CapTextMethodSelect) {
		return ErrNoTextMethodSelect
	}
	if ctl, ok := m.(*proto.Control); ok && ctl.Kind == proto.CtrlSetCursorMode && !c.Remote().Has(proto.CapCursorMetadata) {
		return ErrNoCursorMetadata
	}
	if err := capabilityFor(m, c.Remote()); err != nil {
		return err
	}
	return c.Send(m)
}

// SendKey sends a KEY that came from source (proto.KeySource*). For a helper with input_counts, a CONTROL key_source
// is sent first when source differs from the one last sent on this connection, so the helper can leave keys from the
// key-input field out of its counts. Other helpers get the KEY only.
func (l *Link) SendKey(k *proto.Key, source string) error {
	l.keyMu.Lock()
	defer l.keyMu.Unlock()
	l.mu.Lock()
	c := l.conn
	last := l.keySource
	l.mu.Unlock()
	if c == nil {
		return ErrNotConnected
	}
	if c.Remote().Has(proto.CapInputCounts) && source != last {
		if err := c.Send(&proto.Control{Kind: proto.CtrlKeySource, Source: source}); err != nil {
			return err
		}
		l.mu.Lock()
		if l.conn == c {
			l.keySource = source
		}
		l.mu.Unlock()
	}
	return c.Send(k)
}

// RequestKeyframe sends a keyframe request. Repeated requests within a short time are merged into one.
func (l *Link) RequestKeyframe() {
	l.mu.Lock()
	wait := keyframeInterval - time.Since(l.lastKFReq)
	if wait > 0 {
		if !l.pendingKF {
			l.pendingKF = true
			time.AfterFunc(wait, func() {
				l.mu.Lock()
				l.pendingKF = false
				l.mu.Unlock()
				l.RequestKeyframe()
			})
		}
		l.mu.Unlock()
		return
	}
	l.lastKFReq = time.Now()
	c := l.conn
	l.mu.Unlock()
	if c != nil {
		if err := c.Send(&proto.Control{Kind: proto.CtrlKeyframeRequest}); err != nil {
			l.log.Warn("failed to send keyframe request", "err", err)
		}
	}
}
