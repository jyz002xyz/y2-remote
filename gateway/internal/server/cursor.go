package server

import (
	"encoding/base64"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// ホストのカーソルの中継（docs/ARCHITECTURE.md、docs/IPC.md 4.9・4.10）。
//
//   - 形（CURSOR_SHAPE）は ID ごとに覚えておき、クライアントへは control チャネルで ID ごとに 1 回だけ送る。
//     クライアントが替わったら（control チャネルが開いたら）、送った ID を忘れて送り直す
//   - 状態（CURSOR_STATE）は cursor チャネル（再送なし）で送る。間隔は cursorMinInterval 以上に間引き、
//     間引いた分は最後の状態だけを、間隔が空いた時点で送る
//   - 状態が参照する形を、まだそのクライアントへ送っていなければ、状態の前に形を送る
//     （チャネルが違うので、クライアントは形の届く前の状態を、形が届くまで保留する）
//   - ヘルパーが切断したら、覚えたものをすべて捨て、クライアントへ「描かない」状態を送る

const (
	cursorMinInterval = 33 * time.Millisecond // 状態は 30 Hz まで
	// 覚えておく形の数と、合計（base64）の上限。y2-capture は送った形を 64 個まで覚えて、覚えている形は送り直さない。
	// そのため、ゲートウェイはそれより多く（最大の大きさの形でも数の上限が先に効くように）覚える。
	// 少ないと、y2-capture が送り済みとみなす形をゲートウェイが捨てていて、クライアントへ送れないことが起きる
	maxCursorShapes = 128
	maxCursorBytes  = maxCursorShapes * (ipc.MaxCursorPNG*4/3 + 4)
)

// cursorTarget はカーソルを送る先（*rtc.Peer）。試験では偽物に置き換える。
type cursorTarget interface {
	SendControl(v any)
	SendCursor(v any)
}

type cursorEntry struct {
	msg  map[string]any // クライアントへ送る cursor_shape（png は base64）
	size int
}

type cursorRelay struct {
	target func() cursorTarget // 今のクライアント（いなければ nil）

	mu       sync.Mutex
	shapes   map[uint32]*cursorEntry
	order    []uint32 // 覚えた順（古いものから捨てる）
	bytes    int
	state    *ipc.CursorState
	mode     *ipc.Control
	sentTo   cursorTarget    // sent の対象のクライアント
	sent     map[uint32]bool // sentTo へ送った形の ID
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

// onShape はヘルパーからの形を覚える。同じ ID は同じ内容なので、覚えていれば何もしない。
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
	// 古いものから捨てる（今の状態が使っている形は残す）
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

// onState はヘルパーからの状態を覚え、間隔を守ってクライアントへ送る。
func (r *cursorRelay) onState(s *ipc.CursorState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *s
	r.state = &cp
	if r.timer != nil {
		return // 予定の送信で最新の状態を送る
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

// onMode はヘルパーが知らせた描き方を覚え、クライアントへ知らせる。
func (r *cursorRelay) onMode(c *ipc.Control) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *c
	r.mode = &cp
	if t := r.target(); t != nil {
		t.SendControl(cursorModeMsg(&cp))
	}
}

// reset はヘルパーの切断で、覚えたものを捨て、クライアントへ「描かない」を送る。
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

// controlOpen は新しいクライアントの control チャネルが開いたとき：送った形を忘れ、描き方と今の形を送る。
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

// cursorOpen は cursor チャネルが開いたとき：最後の状態を送る。
func (r *cursorRelay) cursorOpen() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.flushLocked()
}

// ensureShapeLocked は、今の状態が使う形を、まだ送っていなければ t へ送る。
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
