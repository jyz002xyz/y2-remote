// Package cursor は、y2-capture（capture/）が --cursor-fd に書くカーソルのメッセージを読む（2026-12-15。段階 1）。
//
// メッセージの形（すべてリトルエンディアン。capture/cursor_track.h と同じ）：
//
//	ヘッダ 8 バイト：u32 種類、u32 本体の長さ
//	FORMAT（1）：u32 幅、u32 高さ（ストリームの画素）
//	SHAPE（2）：u32 番号、u16 幅、u16 高さ、u16 ホットスポット x、u16 ホットスポット y、幅×高さ×4 バイトの RGBA（乗算済み）
//	STATE（3）：u32 表示（0／1）、u32 形の番号（0＝なし）、i32 x、i32 y
//
// y2-capture は C のプログラムなので、ここでも内容を信頼せず、長さと値の範囲を確かめる。範囲外ならエラーを返し、
// 呼び出し側はそれ以後のメッセージを読まない（ストリームの区切りが分からなくなるため）。
package cursor

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// メッセージの種類
const (
	msgFormat = 1
	msgShape  = 2
	msgState  = 3
)

// 上限（y2-capture の Y2_CURSOR_MAX_W・H と、ストリームの大きさの上限）
const (
	MaxShapeSize  = 384
	MaxStreamSize = 8192
	maxPos        = 65536
)

// Event は Format、Shape、State のどれか。
type Event interface{ isEvent() }

// Format はストリームの大きさ（位置の座標系）。
type Format struct{ Width, Height int }

// Shape はカーソルの形。ID は内容から作る番号（同じ形は同じ番号。0 にはならない）。
// RGBA は幅×高さ×4 バイトの、乗算済みのアルファの RGBA。
type Shape struct {
	ID            uint32
	Width, Height int
	HotX, HotY    int
	RGBA          []byte
}

// State は表示の有無、形の番号、位置（ストリームの画素）。
type State struct {
	Visible bool
	ShapeID uint32
	X, Y    int
}

func (Format) isEvent() {}
func (Shape) isEvent()  {}
func (State) isEvent()  {}

// ErrBad は、メッセージの形が不正なこと。
var ErrBad = errors.New("y2-capture のカーソルのメッセージが不正です")

// Read は r から 1 件読む。r が終われば io.EOF（途中なら io.ErrUnexpectedEOF）。
func Read(r io.Reader) (Event, error) {
	var h [8]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	typ := binary.LittleEndian.Uint32(h[0:])
	n := binary.LittleEndian.Uint32(h[4:])
	switch typ {
	case msgFormat:
		if n != 8 {
			return nil, fmt.Errorf("%w：FORMAT の長さ %d", ErrBad, n)
		}
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, unexpected(err)
		}
		w, hh := binary.LittleEndian.Uint32(b[0:]), binary.LittleEndian.Uint32(b[4:])
		if w == 0 || hh == 0 || w > MaxStreamSize || hh > MaxStreamSize {
			return nil, fmt.Errorf("%w：大きさ %dx%d", ErrBad, w, hh)
		}
		return Format{Width: int(w), Height: int(hh)}, nil
	case msgState:
		if n != 16 {
			return nil, fmt.Errorf("%w：STATE の長さ %d", ErrBad, n)
		}
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, unexpected(err)
		}
		vis := binary.LittleEndian.Uint32(b[0:])
		id := binary.LittleEndian.Uint32(b[4:])
		x := int32(binary.LittleEndian.Uint32(b[8:]))
		y := int32(binary.LittleEndian.Uint32(b[12:]))
		if vis > 1 || (vis == 1 && id == 0) || x <= -maxPos || x >= maxPos || y <= -maxPos || y >= maxPos {
			return nil, fmt.Errorf("%w：STATE の値", ErrBad)
		}
		return State{Visible: vis == 1, ShapeID: id, X: int(x), Y: int(y)}, nil
	case msgShape:
		if n < 12 || n > 12+MaxShapeSize*MaxShapeSize*4 {
			return nil, fmt.Errorf("%w：SHAPE の長さ %d", ErrBad, n)
		}
		var b [12]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, unexpected(err)
		}
		s := Shape{
			ID:     binary.LittleEndian.Uint32(b[0:]),
			Width:  int(binary.LittleEndian.Uint16(b[4:])),
			Height: int(binary.LittleEndian.Uint16(b[6:])),
			HotX:   int(binary.LittleEndian.Uint16(b[8:])),
			HotY:   int(binary.LittleEndian.Uint16(b[10:])),
		}
		if s.ID == 0 || s.Width < 1 || s.Height < 1 || s.Width > MaxShapeSize || s.Height > MaxShapeSize ||
			s.HotX > s.Width || s.HotY > s.Height || int(n) != 12+s.Width*s.Height*4 {
			return nil, fmt.Errorf("%w：SHAPE の値（%dx%d、ホットスポット %d,%d、長さ %d）", ErrBad, s.Width, s.Height, s.HotX, s.HotY, n)
		}
		s.RGBA = make([]byte, s.Width*s.Height*4)
		if _, err := io.ReadFull(r, s.RGBA); err != nil {
			return nil, unexpected(err)
		}
		return s, nil
	}
	return nil, fmt.Errorf("%w：種類 %d", ErrBad, typ)
}

func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
