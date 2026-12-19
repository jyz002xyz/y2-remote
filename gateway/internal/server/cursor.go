package server

import (
	"encoding/base64"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Relaying the host cursor (docs/ARCHITECTURE.md, docs/IPC.md 4.9 and 4.10).
//
//   - Shapes (CURSOR_SHAPE) are remembered per ID and sent to the client on the control channel only once per ID.
//     When the client changes (the control channel opens), the sent IDs are forgotten and shapes are sent again
//   - States (CURSOR_STATE) are sent on the cursor channel (no retransmission). They are thinned to at least
//     cursorMinInterval apart; of the thinned-out states only the last one is sent once the interval has passed
//   - If the shape a state refers to has not been sent to that client yet, the shape is sent before the state
//     (since they use different channels, the client holds a state that arrives before its shape until the shape arrives)
//   - When the helper disconnects, everything remembered is discarded and a "do not draw" state is sent to the client

const (
	cursorMinInterval = 33 * time.Millisecond // states at up to 30 Hz
	// Limits on the number of remembered shapes and their total size (base64). y2-capture remembers up to 64 shapes it
	// has sent and does not resend remembered shapes, so the gateway remembers more than that (such that the count
	// limit applies first even for maximum-size shapes). With fewer, the gateway could have discarded a shape that
	// y2-capture considers already sent, and then be unable to send it to the client
	maxCursorShapes = 128
	maxCursorBytes  = maxCursorShapes * (ipc.MaxCursorPNG*4/3 + 4)
)

// cursorTarget is where the cursor is sent (*rtc.Peer). Tests replace it with a fake.
type cursorTarget interface {
	SendControl(v any)
	SendCursor(v any)
}

type cursorEntry struct {
	msg  map[string]any // cursor_shape to send to the client (png in base64)
	size int
}

type cursorRelay struct {
	target func() cursorTarget // current client (nil if none)

	mu       sync.Mutex
	shapes   map[uint32]*cursorEntry
	order    []uint32 // order remembered (oldest discarded first)
	bytes    int
	state    *ipc.CursorState
	mode     *ipc.Control
	sentTo   cursorTarget    // the client that sent refers to
	sent     map[uint32]bool // IDs of shapes sent to sentTo
	lastSend time.Time
	timer    *time.Timer
	now      func() time.Time
}

func newCursorRelay(target func() cursorTarget) *cursorRelay {
	return &cursorRelay{target: target, shapes: map[uint32]*cursorEntry{}, sent: map[uint32]bool{}, now: time.Now}
}

func cursorShapeMsg(s *ipc.CursorShape) map[string]any {
	return map[string]any{
		"type": "cursor_shape", "id": s.ID, "w": s.Width, "h": s.Height, "hx": s.HotX, "hy": s.HotY,
		"dw": s.DispW, "dh": s.DispH, "png": base64.StdEncoding.EncodeToString(s.PNG),
	}
}

func cursorStateMsg(s *ipc.CursorState) map[string]any {
	return map[string]any{"id": s.ID, "x": s.X, "y": s.Y, "host": s.HostMoved}
}

func cursorModeMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "cursor_mode", "mode": c.Mode, "modes": c.Modes}
}

// onShape remembers a shape from the helper. The same ID always has the same content, so a known ID is ignored.
func (r *cursorRelay) onShape(s *ipc.CursorShape) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.shapes[s.ID] != nil {
		return
	}
	m := cursorShapeMsg(s)
	e := &cursorEntry{msg: m, size: len(m["png"].(string))}
	r.shapes[s.ID] = e
	r.order = append(r.order, s.ID)
	r.bytes += e.size
	// Discard the oldest first (keep the shape the current state uses)
	for len(r.order) > 1 && (len(r.order) > maxCursorShapes || r.bytes > maxCursorBytes) {
		i := 0
		if r.state != nil && r.order[0] == r.state.ID {
			i = 1
		}
		id := r.order[i]
		r.order = append(r.order[:i], r.order[i+1:]...)
		r.bytes -= r.shapes[id].size
		delete(r.shapes, id)
		delete(r.sent, id)
	}
}

// onState remembers a state from the helper and sends it to the client, respecting the interval.
func (r *cursorRelay) onState(s *ipc.CursorState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *s
	r.state = &cp
	if r.timer != nil {
		return // the scheduled send will send the latest state
	}
	if wait := cursorMinInterval - r.now().Sub(r.lastSend); wait > 0 {
		r.timer = time.AfterFunc(wait, func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.timer = nil
			r.flushLocked()
		})
		return
	}
	r.flushLocked()
}

// onMode remembers the drawing mode reported by the helper and tells the client.
func (r *cursorRelay) onMode(c *ipc.Control) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *c
	r.mode = &cp
	if t := r.target(); t != nil {
		t.SendControl(cursorModeMsg(&cp))
	}
}

// reset, on helper disconnect, discards everything remembered and sends "do not draw" to the client.
func (r *cursorRelay) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	had := r.state != nil && r.state.Visible
	r.shapes = map[uint32]*cursorEntry{}
	r.order = nil
	r.bytes = 0
	r.sent = map[uint32]bool{}
	r.mode = nil
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.state = nil
	if t := r.target(); had && t != nil {
		t.SendCursor(cursorStateMsg(&ipc.CursorState{}))
	}
}

// controlOpen runs when a new client's control channel opens: forget the sent shapes, and send the drawing mode and
// the current shape.
func (r *cursorRelay) controlOpen() {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.target()
	if t == nil {
		return
	}
	r.sentTo = t
	r.sent = map[uint32]bool{}
	if r.mode != nil {
		t.SendControl(cursorModeMsg(r.mode))
	}
	r.ensureShapeLocked(t)
}

// cursorOpen runs when the cursor channel opens: send the last state.
func (r *cursorRelay) cursorOpen() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushLocked()
}

// ensureShapeLocked sends the shape the current state uses to t, if it has not been sent yet.
func (r *cursorRelay) ensureShapeLocked(t cursorTarget) {
	if r.sentTo != t {
		r.sentTo = t
		r.sent = map[uint32]bool{}
	}
	if r.state == nil || !r.state.Visible || r.sent[r.state.ID] {
		return
	}
	if e := r.shapes[r.state.ID]; e != nil {
		t.SendControl(e.msg)
		r.sent[r.state.ID] = true
	}
}

func (r *cursorRelay) flushLocked() {
	t := r.target()
	if t == nil || r.state == nil {
		return
	}
	r.ensureShapeLocked(t)
	t.SendCursor(cursorStateMsg(r.state))
	r.lastSend = r.now()
}
