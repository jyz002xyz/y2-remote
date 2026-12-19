package server

import (
	"encoding/base64"
	"encoding/binary"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type fakeCursorTarget struct {
	mu      sync.Mutex
	control []map[string]any
	cursor  []map[string]any
}

func (f *fakeCursorTarget) SendControl(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.control = append(f.control, v.(map[string]any))
}

func (f *fakeCursorTarget) SendCursor(v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursor = append(f.cursor, v.(map[string]any))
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

// 手で進める時計（間引きの間隔を確かめる）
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

// 形は ID ごとに 1 回だけ送り、状態の前に送る。同じ ID の形が再び届いても覚え直さない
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
	r.onState(visible(1, 0.3)) // 送った形に戻る：形は送らない
	clk.t = clk.t.Add(time.Second)
	r.onState(&ipc.CursorState{X: 0.3, Y: 0.5}) // 描かない
	shapes, states, ids := ft.counts()
	if shapes != 2 || states != 4 || ids[0] != 1 || ids[1] != 2 {
		t.Fatalf("形 %d 回 %v、状態 %d 回（期待：形 2 回 [1 2]、状態 4 回）", shapes, ids, states)
	}
	if ft.cursor[3]["id"].(uint32) != 0 {
		t.Fatalf("描かない状態の id が 0 ではありません: %v", ft.cursor[3])
	}
	// 形の中身は base64 の PNG
	png, err := base64.StdEncoding.DecodeString(ft.control[0]["png"].(string))
	if err != nil || len(png) != 100 {
		t.Fatalf("png を戻せません: %v (%d bytes)", err, len(png))
	}
}

// 新しいクライアント（control チャネルが開く）には、形を送り直す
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
		t.Fatalf("新しいクライアントへ：形 %d 回、状態 %d 回（期待 1 回ずつ）", shapes, states)
	}
	if ft2.control[0]["type"] != "cursor_mode" {
		t.Fatalf("最初に描き方を知らせるはず: %v", ft2.control[0])
	}
	// 同じクライアントの control が開き直しても（再接続）、送り直す
	r.controlOpen()
	if shapes, _, _ := ft2.counts(); shapes != 2 {
		t.Fatalf("開き直しで形を送り直していません（%d 回）", shapes)
	}
}

// 状態は 33ms より詰めて送らず、間引いた分は最後の状態だけを後で送る
func TestCursorRelayRateLimit(t *testing.T) {
	ft := &fakeCursorTarget{}
	r := newCursorRelay(func() cursorTarget { return ft })
	r.onShape(shape(1, 100))
	for i := range 10 {
		r.onState(visible(1, float32(i)/10))
	}
	_, states, _ := ft.counts()
	if states != 1 {
		t.Fatalf("すぐに送るのは最初の 1 回だけのはず（%d 回）", states)
	}
	time.Sleep(cursorMinInterval + 50*time.Millisecond)
	ft.mu.Lock()
	n := len(ft.cursor)
	last := ft.cursor[n-1]["x"].(float32)
	ft.mu.Unlock()
	if n != 2 || last != 0.9 {
		t.Fatalf("間隔が空いたら最後の状態だけを送るはず（%d 回、最後の x=%v）", n, last)
	}
}

// 覚える形の数と大きさには上限があり、今の状態が使う形は捨てない
func TestCursorRelayEviction(t *testing.T) {
	ft := &fakeCursorTarget{}
	r, clk := newTestRelay(ft)
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	for id := uint32(2); id < 2+maxCursorShapes+10; id++ {
		r.onShape(shape(id, 100))
	}
	if maxCursorShapes <= 64 {
		t.Fatal("y2-capture が覚える 64 個より多く覚えるはず")
	}
	if len(r.shapes) != maxCursorShapes || r.shapes[1] == nil {
		t.Fatalf("覚えた形 %d 個、今の形（1）がある %v", len(r.shapes), r.shapes[1] != nil)
	}
	if r.shapes[2] != nil {
		t.Fatal("古い形（2）が捨てられていません")
	}
	// 合計の大きさの上限（1 つ 32 KiB → base64 で約 43 KiB）
	r2, _ := newTestRelay(ft)
	for id := uint32(1); id <= maxCursorShapes+20; id++ {
		r2.onShape(shape(id, ipc.MaxCursorPNG))
	}
	if r2.bytes > maxCursorBytes || len(r2.shapes) != maxCursorShapes {
		t.Fatalf("合計 %d bytes、%d 個（上限 %d bytes、数の上限が先に効くはず）", r2.bytes, len(r2.shapes), maxCursorBytes)
	}
	// 捨てた形を後で使う状態が来たら、形は送れない（ヘルパーは送り直さないので、描かない状態として扱われる）
	clk.t = clk.t.Add(time.Second)
	r.onState(visible(3, 0.5))
	shapes, _, _ := ft.counts()
	if shapes != 1 {
		t.Fatalf("捨てた形は送れないはず（形 %d 回）", shapes)
	}
}

// ヘルパーが切断したら、覚えたものを捨てて「描かない」を送る
func TestCursorRelayReset(t *testing.T) {
	ft := &fakeCursorTarget{}
	r, _ := newTestRelay(ft)
	r.onShape(shape(1, 100))
	r.onState(visible(1, 0.1))
	r.reset()
	if len(r.shapes) != 0 || r.state != nil || r.mode != nil {
		t.Fatal("覚えたものが残っています")
	}
	ft.mu.Lock()
	last := ft.cursor[len(ft.cursor)-1]
	ft.mu.Unlock()
	if last["id"].(uint32) != 0 {
		t.Fatalf("描かない状態を送るはず: %v", last)
	}
	// クライアントがいないときも落ちない
	r2, _ := newTestRelay(nil)
	r2.onShape(shape(1, 100))
	r2.onState(visible(1, 0.1))
	r2.onMode(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: ipc.CursorModeClient, Modes: []string{ipc.CursorModeClient}})
	r2.controlOpen()
	r2.cursorOpen()
	r2.reset()
}
