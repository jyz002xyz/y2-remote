// Package cursor reads the cursor messages that y2-capture (capture/) writes to --cursor-fd (2026-12-15; stage 1).
//
// Message format (all little endian; the same as capture/cursor_track.h):
//
//	header, 8 bytes: u32 type, u32 body length
//	FORMAT (1): u32 width, u32 height (stream pixels)
//	SHAPE (2): u32 ID, u16 width, u16 height, u16 hotspot x, u16 hotspot y, width*height*4 bytes of RGBA (premultiplied)
//	STATE (3): u32 visible (0/1), u32 shape ID (0 = none), i32 x, i32 y
//
// y2-capture is a C program, so the content is not trusted here either: lengths and value ranges are checked. Out of
// range values return an error, and the caller stops reading further messages (the stream boundaries are lost).
package cursor

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Message types
const (
	msgFormat = 1
	msgShape  = 2
	msgState  = 3
)

// Limits (y2-capture's Y2_CURSOR_MAX_W/H, and the maximum stream size)
const (
	MaxShapeSize  = 384
	MaxStreamSize = 8192
	maxPos        = 65536
)

// Event is one of Format, Shape or State.
type Event interface{ isEvent() }

// Format is the stream size (the coordinate system of positions).
type Format struct{ Width, Height int }

// Shape is a cursor shape. ID is derived from the content (the same shape has the same ID; never 0).
// RGBA is width*height*4 bytes of RGBA with premultiplied alpha.
type Shape struct {
	ID            uint32
	Width, Height int
	HotX, HotY    int
	RGBA          []byte
}

// State is visibility, shape ID and position (stream pixels).
type State struct {
	Visible bool
	ShapeID uint32
	X, Y    int
}

func (Format) isEvent() {}
func (Shape) isEvent()  {}
func (State) isEvent()  {}

// ErrBad means a message is malformed.
var ErrBad = errors.New("invalid cursor message from y2-capture")

// Read reads one message from r. Returns io.EOF when r ends (io.ErrUnexpectedEOF if it ends midway).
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
			return nil, fmt.Errorf("%w: FORMAT length %d", ErrBad, n)
		}
		var b [8]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, unexpected(err)
		}
		w, hh := binary.LittleEndian.Uint32(b[0:]), binary.LittleEndian.Uint32(b[4:])
		if w == 0 || hh == 0 || w > MaxStreamSize || hh > MaxStreamSize {
			return nil, fmt.Errorf("%w: size %dx%d", ErrBad, w, hh)
		}
		return Format{Width: int(w), Height: int(hh)}, nil
	case msgState:
		if n != 16 {
			return nil, fmt.Errorf("%w: STATE length %d", ErrBad, n)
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
			return nil, fmt.Errorf("%w: STATE values", ErrBad)
		}
		return State{Visible: vis == 1, ShapeID: id, X: int(x), Y: int(y)}, nil
	case msgShape:
		if n < 12 || n > 12+MaxShapeSize*MaxShapeSize*4 {
			return nil, fmt.Errorf("%w: SHAPE length %d", ErrBad, n)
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
			return nil, fmt.Errorf("%w: SHAPE values (%dx%d, hotspot %d,%d, length %d)", ErrBad, s.Width, s.Height, s.HotX, s.HotY, n)
		}
		s.RGBA = make([]byte, s.Width*s.Height*4)
		if _, err := io.ReadFull(r, s.RGBA); err != nil {
			return nil, unexpected(err)
		}
		return s, nil
	}
	return nil, fmt.Errorf("%w: type %d", ErrBad, typ)
}

func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
