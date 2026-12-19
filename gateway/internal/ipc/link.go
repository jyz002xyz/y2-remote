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

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// keyframeInterval is the minimum interval between keyframe requests, so a burst of PLIs does not stall the encoder.
const keyframeInterval = 500 * time.Millisecond

// Status is the helper's connection state.
type Status struct {
	Connected bool
	Hello     proto.Hello
}

// Handlers receive what arrives from the helper. All are called in order from the Link's receive goroutine.
type Handlers struct {
	OnVideo   func(*proto.VideoFrame)
	OnControl func(*proto.Control)
	OnStatus  func(Status)
	// Cursor shape and state (sent only by helpers with cursor_metadata; added 2026-12-15)
	OnCursorShape func(*proto.CursorShape)
	OnCursorState func(*proto.CursorState)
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
}

// SetCapture sets whether screen capture is wanted (whether there are clients). If the helper declared
// capture_on_demand, it sends capture_start / capture_stop when the state changes. When the helper reconnects,
// capture_start is sent again if the wanted state is true.
func (l *Link) SetCapture(want bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.wantCapture = want
	l.mu.Unlock()
	l.syncCapture()
}

// syncCapture brings the state sent on the current connection in line with the wanted state.
func (l *Link) syncCapture() {
	l.mu.Lock()
	c := l.conn
	if c == nil || !c.Remote().Has(proto.CapCaptureOnDemand) || l.sentCapture == l.wantCapture {
		l.mu.Unlock()
		return
	}
	want := l.wantCapture
	l.sentCapture = want
	kind := proto.CtrlCaptureStop
	if want {
		kind = proto.CtrlCaptureStart
	}
	// Send while holding mu so start and stop cannot be reordered (Send has a write deadline)
	err := c.Send(&proto.Control{Kind: kind})
	l.mu.Unlock()
	if err != nil {
		l.log.Warn("cannot send screen capture start/stop", "type", kind, "err", err)
		return
	}
	l.log.Info("asked the helper to "+map[bool]string{true: "start", false: "stop"}[want]+" screen capture", "type", kind)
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

// Run connects and reconnects repeatedly until ctx is done.
func (l *Link) Run(ctx context.Context) {
	backoff := 200 * time.Millisecond
	warned := false
	for ctx.Err() == nil {
		nc, err := proto.Dial(l.path)
		if err != nil {
			if !warned {
				l.log.Info("cannot connect to the helper; retrying", "socket", l.path, "err", err)
				warned = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 2*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff, warned = 200*time.Millisecond, false

		c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleGateway, Capabilities: []string{}}, 3*time.Second)
		if err != nil {
			l.log.Error("handshake with the helper failed; disconnecting", "err", err)
			nc.Close()
			time.Sleep(time.Second)
			continue
		}
		l.serve(ctx, c)
	}
}

func (l *Link) serve(ctx context.Context, c *proto.Conn) {
	remote := c.Remote()
	l.log.Info("connected to the helper", "platform", remote.Platform, "capabilities", remote.Capabilities)
	l.mu.Lock()
	l.conn = c
	l.sentCapture = false
	l.statusCache = Status{Connected: true, Hello: remote}
	l.mu.Unlock()
	l.notify()
	l.syncCapture()

	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

recv:
	for {
		m, err := c.Recv()
		if err != nil {
			switch {
			case ctx.Err() != nil || l.stopping.Load():
				l.log.Info("helper connection closed while the gateway was stopping", "err", err)
			case errors.Is(err, io.EOF) || proto.IsClosed(err):
				l.log.Info("helper connection closed")
			default:
				l.log.Error("invalid message from the helper; disconnecting", "err", err)
			}
			break recv
		}
		switch v := m.(type) {
		case *proto.VideoFrame:
			if l.h.OnVideo != nil {
				l.h.OnVideo(v)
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
	return c.Send(m)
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
