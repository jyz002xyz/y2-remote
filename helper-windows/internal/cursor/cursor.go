// Package cursor reads the metadata messages that y2-wincap (capture-win/) writes to its metadata pipe, and converts
// cursor shapes and states into IPC messages.
//
// The format is the one y2-capture uses on Linux (helper-linux/internal/cursor), so that both helpers share one
// description. All values are little endian:
//
//	header, 8 bytes: u32 type, u32 body length
//	FORMAT (1): u32 width, u32 height (frame pixels: the coordinate system of positions)
//	SHAPE (2): u32 ID, u16 width, u16 height, u16 hotspot x, u16 hotspot y, width*height*4 bytes of RGBA (premultiplied)
//	STATE (3): u32 visible (0/1), u32 shape ID (0 = none), i32 x, i32 y
//
// Windows adds one message:
//
//	MONITOR (4): i32 left, i32 top, u32 width, u32 height: the captured output in virtual-desktop coordinates
//	(DXGI_OUTPUT_DESC.DesktopCoordinates), used to map pointer input onto the virtual desktop
//
// y2-wincap is native code, so the content is not trusted: lengths and ranges are checked, and an invalid message
// stops the reader (the message boundaries are lost).
package cursor

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Message types
const (
	msgFormat  = 1
	msgShape   = 2
	msgState   = 3
	msgMonitor = 4
)

// Limits (y2-wincap's Y2W_CURSOR_MAX and the largest frame)
const (
	MaxShapeSize  = 256
	MaxStreamSize = 8192
	maxPos        = 65536
	// maxDesk bounds virtual-desktop coordinates (Windows limits the virtual screen to 32767 in each direction)
	maxDesk = 1 << 15
)

// Event is one of Format, Shape, State or Monitor.
type Event interface{ isEvent() }

// Format is the frame size (the coordinate system of positions).
type Format struct{ Width, Height int }

// Shape is a cursor shape. ID is derived from the content (never 0). RGBA is width*height*4 bytes, premultiplied.
type Shape struct {
	ID            uint32
	Width, Height int
	HotX, HotY    int
	RGBA          []byte
}

// State is visibility, shape ID and position (frame pixels).
type State struct {
	Visible bool
	ShapeID uint32
	X, Y    int
}

// Monitor is the captured output in virtual-desktop coordinates.
type Monitor struct {
	Left, Top     int
	Width, Height int
}

func (Format) isEvent()  {}
func (Shape) isEvent()   {}
func (State) isEvent()   {}
func (Monitor) isEvent() {}

// ErrBad means a message is malformed.
var ErrBad = errors.New("invalid metadata message from y2-wincap")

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
	case msgMonitor:
		if n != 16 {
			return nil, fmt.Errorf("%w: MONITOR length %d", ErrBad, n)
		}
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, unexpected(err)
		}
		m := Monitor{
			Left:   int(int32(binary.LittleEndian.Uint32(b[0:]))),
			Top:    int(int32(binary.LittleEndian.Uint32(b[4:]))),
			Width:  int(binary.LittleEndian.Uint32(b[8:])),
			Height: int(binary.LittleEndian.Uint32(b[12:])),
		}
		if m.Width < 1 || m.Height < 1 || m.Width > MaxStreamSize || m.Height > MaxStreamSize ||
			m.Left <= -maxDesk || m.Top <= -maxDesk || m.Left+m.Width > maxDesk || m.Top+m.Height > maxDesk {
			return nil, fmt.Errorf("%w: MONITOR values", ErrBad)
		}
		return m, nil
	}
	return nil, fmt.Errorf("%w: type %d", ErrBad, typ)
}

func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
