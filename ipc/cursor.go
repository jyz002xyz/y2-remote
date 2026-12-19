package ipc

import (
	"bytes"
	"encoding/binary"
	"math"
)

// ホストのカーソルを手元で描くためのメッセージ（helper → gateway。cursor_metadata capability。2026-12-15 追加）。
// docs/IPC.md の 4.9・4.10、docs/ARCHITECTURE.md。

// カーソルの形の上限
const (
	// MaxCursorSize は形の画像の幅・高さの上限（画素）。大きい形はヘルパーが縮小する
	MaxCursorSize = 256
	// MaxCursorPNG は形の画像（PNG）のバイト数の上限。ゲートウェイは base64 にして JSON で DataChannel の
	// 1 メッセージ（pion の上限 64 KiB）で送るので、それに収まる大きさにする。超えるときはヘルパーが縮小する
	MaxCursorPNG = 32 << 10
)

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// CursorShape はカーソルの形（画像）。ID は内容から作る識別子（0 以外）。同じ ID は同じ内容を表すので、
// ゲートウェイは ID ごとに 1 回だけクライアントへ送ればよい。
//
// PNG は RGBA（アルファは乗算していない）で、幅・高さは Width・Height と一致する。
// HotX・HotY はホットスポット（画像の画素の位置、0 ≤ HotX ≤ Width）。
// DispW・DispH は、カーソルを映像に重ねたときの大きさを、映像の幅・高さに対する割合で表す（0 より大きく 1 以下）。
// 映像を縮小して送っていても、画像を縮小していても、クライアントはこの割合で描けば元の大きさになる。
type CursorShape struct {
	ID            uint32
	Width, Height uint16
	HotX, HotY    uint16
	DispW, DispH  float32
	PNG           []byte
}

const cursorShapeHeader = 4 + 2*4 + 4*2

func (*CursorShape) Type() MsgType { return TypeCursorShape }

func (s *CursorShape) Validate() error {
	if s.ID == 0 {
		return invalid("CURSOR_SHAPE の id 0 は使えません")
	}
	if s.Width < 1 || s.Height < 1 || s.Width > MaxCursorSize || s.Height > MaxCursorSize {
		return invalid("CURSOR_SHAPE の大きさが不正です (%dx%d)", s.Width, s.Height)
	}
	if s.HotX > s.Width || s.HotY > s.Height {
		return invalid("CURSOR_SHAPE のホットスポットが画像の外です (%d,%d)", s.HotX, s.HotY)
	}
	if !dispFloat(s.DispW) || !dispFloat(s.DispH) {
		return invalid("CURSOR_SHAPE の表示の大きさが不正です (%v, %v)", s.DispW, s.DispH)
	}
	if len(s.PNG) > MaxCursorPNG {
		return invalid("CURSOR_SHAPE の画像が大きすぎます (%d bytes)", len(s.PNG))
	}
	w, h, ok := pngSize(s.PNG)
	if !ok {
		return invalid("CURSOR_SHAPE の画像が PNG ではありません")
	}
	if w != uint32(s.Width) || h != uint32(s.Height) {
		return invalid("CURSOR_SHAPE の画像の大きさが一致しません (%dx%d と %dx%d)", w, h, s.Width, s.Height)
	}
	return nil
}

func dispFloat(f float32) bool {
	return !math.IsNaN(float64(f)) && f > 0 && f <= 1
}

// pngSize は PNG の署名と最初のチャンク（IHDR）だけを読み、幅と高さを返す（画素は展開しない）。
func pngSize(b []byte) (w, h uint32, ok bool) {
	// 署名 8 + 長さ 4 + "IHDR" 4 + 幅 4 + 高さ 4
	if len(b) < 24 || !bytes.Equal(b[:8], pngSignature) || binary.BigEndian.Uint32(b[8:12]) != 13 || string(b[12:16]) != "IHDR" {
		return 0, 0, false
	}
	return binary.BigEndian.Uint32(b[16:20]), binary.BigEndian.Uint32(b[20:24]), true
}

func (s *CursorShape) appendPayload(dst []byte) ([]byte, error) {
	dst = binary.BigEndian.AppendUint32(dst, s.ID)
	dst = binary.BigEndian.AppendUint16(dst, s.Width)
	dst = binary.BigEndian.AppendUint16(dst, s.Height)
	dst = binary.BigEndian.AppendUint16(dst, s.HotX)
	dst = binary.BigEndian.AppendUint16(dst, s.HotY)
	dst = appendXY(dst, s.DispW, s.DispH)
	return append(dst, s.PNG...), nil
}

func decodeCursorShape(p []byte) (*CursorShape, error) {
	if len(p) < cursorShapeHeader {
		return nil, invalid("CURSOR_SHAPE が短すぎます (%d bytes)", len(p))
	}
	if len(p)-cursorShapeHeader > MaxCursorPNG {
		return nil, invalid("CURSOR_SHAPE の画像が大きすぎます (%d bytes)", len(p)-cursorShapeHeader)
	}
	s := &CursorShape{
		ID:     binary.BigEndian.Uint32(p[0:4]),
		Width:  binary.BigEndian.Uint16(p[4:6]),
		Height: binary.BigEndian.Uint16(p[6:8]),
		HotX:   binary.BigEndian.Uint16(p[8:10]),
		HotY:   binary.BigEndian.Uint16(p[10:12]),
		PNG:    p[cursorShapeHeader:],
	}
	s.DispW, s.DispH = readXY(p[12:20])
	return s, s.Validate()
}

// CursorState はカーソルの状態。Visible が false のとき（映像の外・隠れている・形が空）は ID 0 で、
// クライアントはカーソルを描かない。X, Y はホットスポットの位置（映像に対する正規化座標 0..1）。
// 隠れているときは最後の位置を入れる。
//
// HostMoved は、ヘルパーが最近注入した位置と合わない、つまりホスト側（ホストのマウスやアプリ）で動いたこと。
// クライアントは、手元で操作している間は手元のポインタの位置に描き、HostMoved のときだけこの位置に描く。
type CursorState struct {
	Visible   bool
	HostMoved bool
	ID        uint32
	X, Y      float32
}

const (
	cursorStatePayloadLen = 1 + 4 + 8
	flagCursorVisible     = 1 << 0
	flagCursorHostMoved   = 1 << 1
)

func (*CursorState) Type() MsgType { return TypeCursorState }

func (s *CursorState) Validate() error {
	if s.Visible != (s.ID != 0) {
		return invalid("CURSOR_STATE は、表示するときだけ id を持ちます (visible=%v, id=%d)", s.Visible, s.ID)
	}
	if !unitFloat(s.X) || !unitFloat(s.Y) {
		return invalid("CURSOR_STATE の座標が 0..1 の範囲外です (%v, %v)", s.X, s.Y)
	}
	return nil
}

func (s *CursorState) appendPayload(dst []byte) ([]byte, error) {
	var f byte
	if s.Visible {
		f |= flagCursorVisible
	}
	if s.HostMoved {
		f |= flagCursorHostMoved
	}
	dst = append(dst, f)
	dst = binary.BigEndian.AppendUint32(dst, s.ID)
	return appendXY(dst, s.X, s.Y), nil
}

func decodeCursorState(p []byte) (*CursorState, error) {
	if len(p) != cursorStatePayloadLen {
		return nil, invalid("CURSOR_STATE の長さが不正です (%d bytes)", len(p))
	}
	f := p[0]
	if f&^(flagCursorVisible|flagCursorHostMoved) != 0 {
		return nil, invalid("CURSOR_STATE の未定義フラグ (0x%02x)", f)
	}
	s := &CursorState{
		Visible:   f&flagCursorVisible != 0,
		HostMoved: f&flagCursorHostMoved != 0,
		ID:        binary.BigEndian.Uint32(p[1:5]),
	}
	s.X, s.Y = readXY(p[5:13])
	return s, s.Validate()
}
