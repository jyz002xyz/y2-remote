package main

import (
	"bytes"
	"hash/fnv"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// The mock host cursor (cursor_metadata, added 2026-12-15). The screen is not captured, so the shapes are drawn here.
//   - An arrow in the left half of the video and an I-beam in the right half (to check shape switching)
//   - It moves to injected positions (MOTION, BUTTON, WHEEL) without marking them as host-side moves
//   - Every -cursor-host-move interval, it pretends to move on the host side, to a position on a circle
//   - set_cursor_mode switches the drawing mode (in embedded mode it sends "not drawn" and no further state)
//
// No cursor is actually drawn into the video (ffmpeg's testsrc2).

// Size of the shape in video pixels (the size when overlaid on the -width x -height video)
const mockCursorPx = 24

type mockShape struct {
	msg *ipc.CursorShape
}

var mockShapes = sync.OnceValue(func() [2]mockShape {
	return [2]mockShape{drawArrow(), drawIBeam()}
})

func shapeFrom(img *image.NRGBA, hx, hy int) mockShape {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	h := fnv.New32a()
	h.Write(img.Pix)
	h.Write([]byte{byte(hx), byte(hy)})
	id := h.Sum32()
	if id == 0 {
		id = 1
	}
	w, ht := img.Rect.Dx(), img.Rect.Dy()
	return mockShape{msg: &ipc.CursorShape{ID: id, Width: uint16(w), Height: uint16(ht), HotX: uint16(hx), HotY: uint16(hy), PNG: buf.Bytes()}}
}

// drawArrow draws a 24x24 arrow (white with a black outline). The hotspot is the tip at the top left.
func drawArrow() mockShape {
	img := image.NewNRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 18; y++ {
		for x := 0; x <= y*2/3 && x < 12; x++ {
			c := color.NRGBA{255, 255, 255, 255}
			if x == 0 || x == y*2/3 || y == 17 {
				c = color.NRGBA{0, 0, 0, 255}
			}
			img.SetNRGBA(x+2, y+2, c)
		}
	}
	return shapeFrom(img, 2, 2)
}

// drawIBeam draws a 24x24 I-beam (black with a white outline). The hotspot is the center.
func drawIBeam() mockShape {
	img := image.NewNRGBA(image.Rect(0, 0, 24, 24))
	set := func(x, y int, c color.NRGBA) { img.SetNRGBA(x, y, c) }
	for y := 3; y <= 20; y++ {
		for x := 10; x <= 13; x++ {
			set(x, y, color.NRGBA{255, 255, 255, 255})
		}
		set(11, y, color.NRGBA{0, 0, 0, 255})
		set(12, y, color.NRGBA{0, 0, 0, 255})
	}
	for x := 7; x <= 16; x++ {
		set(x, 3, color.NRGBA{0, 0, 0, 255})
		set(x, 20, color.NRGBA{0, 0, 0, 255})
	}
	return shapeFrom(img, 12, 12)
}

type mockCursor struct {
	send   func(ipc.Message) error
	modes  []string
	vw, vh int // video size (for computing the display size)

	mu   sync.Mutex
	mode string
	x, y float32
	sent map[uint32]bool
	last time.Time // when input last moved the cursor
}

func newMockCursor(send func(ipc.Message) error, modes []string, vw, vh int) *mockCursor {
	return &mockCursor{send: send, modes: modes, mode: modes[0], x: 0.25, y: 0.5, vw: vw, vh: vh, sent: map[uint32]bool{}}
}

func (m *mockCursor) modeMsg() *ipc.Control {
	return &ipc.Control{Kind: ipc.CtrlCursorMode, Mode: m.mode, Modes: m.modes}
}

// start reports the drawing mode and sends the initial state.
func (m *mockCursor) start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.send(m.modeMsg()); err != nil {
		return err
	}
	return m.stateLocked(true)
}

// setSize handles a change of the video size (set_video).
func (m *mockCursor) setSize(w, h int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vw, m.vh = w, h // the display size changes, so the shape ID changes too (sizedID)
}

// sizedID mixes the video size (the display size) into the shape ID. IDs must differ for each content, and the
// content includes the display size.
func sizedID(id uint32, w, h int) uint32 {
	f := fnv.New32a()
	f.Write([]byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id), byte(w >> 8), byte(w), byte(h >> 8), byte(h)})
	if v := f.Sum32(); v != 0 {
		return v
	}
	return 1
}

// setMode handles set_cursor_mode. Unknown modes are ignored and the current mode is reported again.
func (m *mockCursor) setMode(mode string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, v := range m.modes {
		if v == mode {
			m.mode = mode
		}
	}
	_ = m.send(m.modeMsg())
	if m.mode == ipc.CursorModeEmbedded {
		_ = m.send(&ipc.CursorState{X: m.x, Y: m.y})
	} else {
		_ = m.stateLocked(true)
	}
	return m.mode
}

// injected moves the cursor to an injected position (not a host-side move).
func (m *mockCursor) injected(x, y float32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.x, m.y = x, y
	m.last = time.Now()
	_ = m.stateLocked(false)
}

// quietFor tells how much of d is left since input last moved the cursor (0 or less: none).
func (m *mockCursor) quietFor(now time.Time, d time.Duration) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.last.IsZero() {
		return 0
	}
	return d - now.Sub(m.last)
}

// hostMove pretends the cursor moved on the host side (t is the elapsed time; it goes around a circle).
func (m *mockCursor) hostMove(t time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := t.Seconds()
	m.x = float32(0.5 + 0.3*math.Cos(a))
	m.y = float32(0.5 + 0.3*math.Sin(a))
	_ = m.stateLocked(true)
}

func (m *mockCursor) stateLocked(host bool) error {
	if m.mode != ipc.CursorModeClient {
		return nil
	}
	s := mockShapes()[0]
	if m.x >= 0.5 {
		s = mockShapes()[1]
	}
	id := sizedID(s.msg.ID, m.vw, m.vh)
	if !m.sent[id] {
		cp := *s.msg
		cp.ID = id
		cp.DispW = float32(mockCursorPx) / float32(m.vw)
		cp.DispH = float32(mockCursorPx) / float32(m.vh)
		if err := m.send(&cp); err != nil {
			return err
		}
		m.sent[id] = true
	}
	return m.send(&ipc.CursorState{Visible: true, HostMoved: host, ID: id, X: m.x, Y: m.y})
}

// runHostMoves pretends a host-side move one interval after the last move or the last input, whichever was later (does
// nothing if every is 0). Right after input it must not move: with a mouse the page puts the text being composed next to
// the host cursor, so a move between a click and the check of the position made that check fail. It must not take longer
// than the interval either: the page's self-test waits for a move after its own (selftestCursor, 5 seconds).
func (m *mockCursor) runHostMoves(stop <-chan struct{}, every time.Duration) {
	if every <= 0 {
		return
	}
	t0 := time.Now()
	next := time.NewTimer(every)
	defer next.Stop()
	for {
		select {
		case <-stop:
			return
		case <-next.C:
			now := time.Now()
			if left := m.quietFor(now, every); left > 0 {
				next.Reset(left)
				continue
			}
			m.hostMove(now.Sub(t0))
			next.Reset(every)
		}
	}
}
