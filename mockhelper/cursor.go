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

// モックのホストのカーソル（cursor_metadata。2026-12-15 追加）。画面は取得しないので、形は自前で描く。
//   - 映像の左半分では矢印、右半分では I ビームの形にする（形の切り替えの確認用）
//   - 注入された位置（MOTION・BUTTON・WHEEL）に動かし、ホスト側で動いたことにはしない
//   - -cursor-host-move の間隔ごとに、ホスト側で動いたことにして、円の上の位置へ動かす
//   - set_cursor_mode で描き方を切り替える（embedded のときは「描かない」を送り、状態を送らない）
//
// 映像（ffmpeg の testsrc2）には実際にはカーソルを描かない。

// 映像の画素での形の大きさ（-width・-height の映像に重ねたときの大きさ）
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

// drawArrow は 24×24 の矢印（黒い縁の白）。ホットスポットは左上の先端。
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

// drawIBeam は 24×24 の I ビーム（白い縁の黒）。ホットスポットは中央。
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
	vw, vh int // 映像の大きさ（表示の大きさの計算用）

	mu   sync.Mutex
	mode string
	x, y float32
	sent map[uint32]bool
}

func newMockCursor(send func(ipc.Message) error, modes []string, vw, vh int) *mockCursor {
	return &mockCursor{send: send, modes: modes, mode: modes[0], x: 0.25, y: 0.5, vw: vw, vh: vh, sent: map[uint32]bool{}}
}

func (m *mockCursor) modeMsg() *ipc.Control {
	return &ipc.Control{Kind: ipc.CtrlCursorMode, Mode: m.mode, Modes: m.modes}
}

// start は描き方を知らせ、最初の状態を送る。
func (m *mockCursor) start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.send(m.modeMsg()); err != nil {
		return err
	}
	return m.stateLocked(true)
}

// setSize は映像の大きさの変更（set_video）。
func (m *mockCursor) setSize(w, h int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.vw, m.vh = w, h // 表示の大きさが変わるので、形の ID も変わる（sizedID）
}

// sizedID は、形の ID に映像の大きさ（表示の大きさ）を混ぜる。ID は内容（表示の大きさを含む）ごとに違う必要がある。
func sizedID(id uint32, w, h int) uint32 {
	f := fnv.New32a()
	f.Write([]byte{byte(id >> 24), byte(id >> 16), byte(id >> 8), byte(id), byte(w >> 8), byte(w), byte(h >> 8), byte(h)})
	if v := f.Sum32(); v != 0 {
		return v
	}
	return 1
}

// setMode は set_cursor_mode。知らない描き方は無視して、今の描き方を知らせ直す。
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

// injected は注入された位置へ動かす（ホスト側の動きではない）。
func (m *mockCursor) injected(x, y float32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.x, m.y = x, y
	_ = m.stateLocked(false)
}

// hostMove はホスト側で動いたことにする（t は経過時間。円の上を回る）。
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

// runHostMoves は every ごとにホスト側で動いたことにする（0 なら何もしない）。
func (m *mockCursor) runHostMoves(stop <-chan struct{}, every time.Duration) {
	if every <= 0 {
		return
	}
	t0 := time.Now()
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			return
		case now := <-tk.C:
			m.hostMove(now.Sub(t0))
		}
	}
}
