package server

import (
	"encoding/base64"
	"encoding/binary"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type fakeCursorTarget struct {
	mu      sync.Mutex
	control []map[string]any
	cursor  []map[string]any
	early   []uint32 // IDs of states sent before their shape (they use two channels, so only the order here can tell)
}

func (f *fakeCursorTarget) SendControl(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.control = append(f.control, v.(map[string]any))
}

func (f *fakeCursorTarget) SendCursor(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := v.(map[string]any)
	f.cursor = append(f.cursor, m)
	id := m["id"].(uint32)
	if id != 0 && !slices.ContainsFunc(f.control, func(c map[string]any) bool { return c["type"] == "cursor_shape" && c["id"] == id }) {
		f.early = append(f.early, id)
	}
}

func (f *fakeCursorTarget) counts() (shapes int, states int, ids []uint32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.control {
		if m["type"] == "cursor_shape" {
			shapes++
			ids = append(ids, m["id"].(uint32))
		}
	}
	return shapes, len(f.cursor), ids
}

func testPNG(w, h uint32, n int) []byte {
	b := make([]byte, n)
	copy(b, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	binary.BigEndian.PutUint32(b[8:], 13)
	copy(b[12:], "IHDR")
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	return b
}

func shape(id uint32, n int) *ipc.CursorShape {
	return &ipc.CursorShape{ID: id, Width: 24, Height: 24, HotX: 4, HotY: 4, DispW: 0.02, DispH: 0.03, PNG: testPNG(24, 24, n)}
}

func visible(id uint32, x float32) *ipc.CursorState {
	return &ipc.CursorState{Visible: true, ID: id, X: x, Y: 0.5}
}

// A clock advanced by hand (to check the thinning interval)
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newTestRelay(target *fakeCursorTarget) (*cursorRelay, *fakeClock) {
	var cur cursorTarget
	if target != nil {
		cur = target
	}
	r := newCursorRelay(func() cursorTarget { return cur })
	clk := &fakeClock{t: time.Unix(1000, 0)}
	r.now = clk.now
	return r, clk
}

// A shape is sent only once per ID, before the state. A shape with the same ID arriving again is not re-remembered
func TestCursorRelayShapeOncePerID(t *testing.T) {
	ft := &fakeCursorTarget{}
	r, clk := newTestRelay(ft)
	r.controlOpen()
	r.onShape(shape(1, 100))
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	clk.t = clk.t.Add(time.Second)
	r.onShape(shape(2, 100))
	r.onState(visible(2, 0.2))
	clk.t = clk.t.Add(time.Second)
	r.onState(visible(1, 0.3)) // back to a shape already sent: the shape is not sent
	clk.t = clk.t.Add(time.Second)
	r.onState(&ipc.CursorState{X: 0.3, Y: 0.5}) // do not draw
	shapes, states, ids := ft.counts()
	if shapes != 2 || states != 4 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("shapes %d times %v, states %d times (want: shapes 2 times [1 2], states 4 times)", shapes, ids, states)
	}
	if len(ft.early) != 0 {
		t.Fatalf("states sent before their shape: %v", ft.early)
	}
	if ft.cursor[3]["id"].(uint32) != 0 {
		t.Fatalf("id of the do-not-draw state is not 0: %v", ft.cursor[3])
	}
	// The shape content is a base64 PNG
	png, err := base64.StdEncoding.DecodeString(ft.control[0]["png"].(string))
	if err != nil || len(png) != 100 {
		t.Fatalf("cannot decode png: %v (%d bytes)", err, len(png))
	}
}

// A new client (control channel opens) gets the shapes again
func TestCursorRelayResendOnNewClient(t *testing.T) {
	ft := &fakeCursorTarget{}
	var cur cursorTarget = ft
	r := newCursorRelay(func() cursorTarget { return cur })
	r.onMode(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: ipc.CursorModeClient, Modes: []string{ipc.CursorModeClient}})
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	ft2 := &fakeCursorTarget{}
	cur = ft2
	r.controlOpen()
	r.cursorOpen()
	shapes, states, _ := ft2.counts()
	if shapes != 1 || states != 1 {
		t.Fatalf("to the new client: shapes %d times, states %d times (want 1 each)", shapes, states)
	}
	if len(ft2.early) != 0 {
		t.Fatalf("to the new client: states sent before their shape: %v", ft2.early)
	}
	if ft2.control[0]["type"] != "cursor_mode" {
		t.Fatalf("the drawing mode should be sent first: %v", ft2.control[0])
	}
	// When the same client's control channel reopens (reconnect), shapes are sent again
	r.controlOpen()
	if shapes, _, _ := ft2.counts(); shapes != 2 {
		t.Fatalf("shapes not resent on reopen (%d times)", shapes)
	}
}

// States are not sent more often than every 33ms; of the thinned-out states only the last one is sent later
func TestCursorRelayRateLimit(t *testing.T) {
	ft := &fakeCursorTarget{}
	r := newCursorRelay(func() cursorTarget { return ft })
	r.onShape(shape(1, 100))
	for i := range 10 {
		r.onState(visible(1, float32(i)/10))
	}
	_, states, _ := ft.counts()
	if states != 1 {
		t.Fatalf("only the first state should be sent immediately (%d times)", states)
	}
	time.Sleep(cursorMinInterval + 50*time.Millisecond)
	ft.mu.Lock()
	n := len(ft.cursor)
	last := ft.cursor[n-1]["x"].(float32)
	ft.mu.Unlock()
	if n != 2 || last != 0.9 {
		t.Fatalf("after the interval only the last state should be sent (%d times, last x=%v)", n, last)
	}
}

// The number and size of remembered shapes are limited, and the shape the current state uses is never discarded
func TestCursorRelayEviction(t *testing.T) {
	ft := &fakeCursorTarget{}
	r, clk := newTestRelay(ft)
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	for id := uint32(2); id < 2+maxCursorShapes+10; id++ {
		r.onShape(shape(id, 100))
	}
	if maxCursorShapes <= 64 {
		t.Fatal("should remember more than the 64 shapes y2-capture remembers")
	}
	if len(r.shapes) != maxCursorShapes || r.shapes[1] == nil {
		t.Fatalf("remembered %d shapes, current shape (1) present %v", len(r.shapes), r.shapes[1] != nil)
	}
	if r.shapes[2] != nil {
		t.Fatal("old shape (2) was not discarded")
	}
	// Limit on the total size (32 KiB each -> about 43 KiB in base64)
	r2, _ := newTestRelay(ft)
	for id := uint32(1); id <= maxCursorShapes+20; id++ {
		r2.onShape(shape(id, ipc.MaxCursorPNG))
	}
	if r2.bytes > maxCursorBytes || len(r2.shapes) != maxCursorShapes {
		t.Fatalf("total %d bytes, %d shapes (limit %d bytes; the count limit should apply first)", r2.bytes, len(r2.shapes), maxCursorBytes)
	}
	// If a later state uses a discarded shape, the shape cannot be sent (the helper does not resend it, so it is
	// treated as a do-not-draw state)
	clk.t = clk.t.Add(time.Second)
	r.onState(visible(3, 0.5))
	shapes, _, _ := ft.counts()
	if shapes != 1 {
		t.Fatalf("a discarded shape should not be sent (shapes %d times)", shapes)
	}
}

// When the helper disconnects, everything remembered is discarded and "do not draw" is sent
func TestCursorRelayReset(t *testing.T) {
	ft := &fakeCursorTarget{}
	r, _ := newTestRelay(ft)
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	r.reset()
	if len(r.shapes) != 0 || r.state != nil || r.mode != nil {
		t.Fatal("remembered state remains")
	}
	ft.mu.Lock()
	last := ft.cursor[len(ft.cursor)-1]
	ft.mu.Unlock()
	if last["id"].(uint32) != 0 {
		t.Fatalf("a do-not-draw state should be sent: %v", last)
	}
	// Does not crash when there is no client
	r2, _ := newTestRelay(nil)
	r2.onShape(shape(1, 100))
	r2.onState(visible(1, 0.1))
	r2.onMode(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: ipc.CursorModeClient, Modes: []string{ipc.CursorModeClient}})
	r2.controlOpen()
	r2.cursorOpen()
	r2.reset()
}
