package ipc

import (
	"bytes"
	"encoding/binary"
	"math"
)

// Messages for drawing the host cursor locally (helper -> gateway, cursor_metadata capability, added 2026-12-15).
// See docs/IPC.md sections 4.9 and 4.10, and docs/ARCHITECTURE.md.

// Cursor shape limits
const (
	// MaxCursorSize is the maximum width and height of the shape image (pixels). The helper scales down larger shapes
	MaxCursorSize = 256
	// MaxCursorPNG is the maximum size in bytes of the shape image (PNG). The gateway sends it base64-encoded in JSON
	// as one DataChannel message (pion's limit is 64 KiB), so it must fit in that. The helper scales it down if it
	// is larger
	MaxCursorPNG = 32 << 10
)

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

// CursorShape is the cursor shape (an image). ID is a non-zero identifier derived from the content. The same ID
// always means the same content, so the gateway only needs to send each ID to a client once.
//
// PNG is RGBA (non-premultiplied alpha), and its width and height match Width and Height.
// HotX and HotY are the hotspot (a pixel position in the image, 0 <= HotX <= Width).
// DispW and DispH give the size of the cursor when overlaid on the video, as a fraction of the video width and
// height (greater than 0 and at most 1). Even when the video or the image is sent scaled down, the client gets the
// original size by drawing with these fractions.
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
		return invalid("CURSOR_SHAPE id 0 is not allowed")
	}
	if s.Width < 1 || s.Height < 1 || s.Width > MaxCursorSize || s.Height > MaxCursorSize {
		return invalid("invalid CURSOR_SHAPE size (%dx%d)", s.Width, s.Height)
	}
	if s.HotX > s.Width || s.HotY > s.Height {
		return invalid("CURSOR_SHAPE hotspot is outside the image (%d,%d)", s.HotX, s.HotY)
	}
	if !dispFloat(s.DispW) || !dispFloat(s.DispH) {
		return invalid("invalid CURSOR_SHAPE display size (%v, %v)", s.DispW, s.DispH)
	}
	if len(s.PNG) > MaxCursorPNG {
		return invalid("CURSOR_SHAPE image is too large (%d bytes)", len(s.PNG))
	}
	w, h, ok := pngSize(s.PNG)
	if !ok {
		return invalid("CURSOR_SHAPE image is not a PNG")
	}
	if w != uint32(s.Width) || h != uint32(s.Height) {
		return invalid("CURSOR_SHAPE image size does not match (%dx%d vs %dx%d)", w, h, s.Width, s.Height)
	}
	return nil
}

func dispFloat(f float32) bool {
	return !math.IsNaN(float64(f)) && f > 0 && f <= 1
}

// pngSize reads only the PNG signature and the first chunk (IHDR) and returns the width and height (it does not
// decode pixels).
func pngSize(b []byte) (w, h uint32, ok bool) {
	// signature 8 + length 4 + "IHDR" 4 + width 4 + height 4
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
		return nil, invalid("CURSOR_SHAPE is too short (%d bytes)", len(p))
	}
	if len(p)-cursorShapeHeader > MaxCursorPNG {
		return nil, invalid("CURSOR_SHAPE image is too large (%d bytes)", len(p)-cursorShapeHeader)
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

// CursorState is the cursor state. When Visible is false (outside the video, hidden, or an empty shape) the ID is 0
// and the client does not draw the cursor. X, Y is the hotspot position (coordinates normalized to the video, 0..1).
// When hidden, the last position is sent.
//
// HostMoved means the position does not match what the helper recently injected, i.e. it was moved on the host side
// (by the host mouse or an application). While the user is operating locally, the client draws at the local pointer
// position, and draws at this position only when HostMoved is set.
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
		return invalid("CURSOR_STATE has an id only when visible (visible=%v, id=%d)", s.Visible, s.ID)
	}
	if !unitFloat(s.X) || !unitFloat(s.Y) {
		return invalid("CURSOR_STATE coordinates are outside 0..1 (%v, %v)", s.X, s.Y)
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
		return nil, invalid("invalid CURSOR_STATE length (%d bytes)", len(p))
	}
	f := p[0]
	if f&^(flagCursorVisible|flagCursorHostMoved) != 0 {
		return nil, invalid("undefined CURSOR_STATE flags (0x%02x)", f)
	}
	s := &CursorState{
		Visible:   f&flagCursorVisible != 0,
		HostMoved: f&flagCursorHostMoved != 0,
		ID:        binary.BigEndian.Uint32(p[1:5]),
	}
	s.X, s.Y = readXY(p[5:13])
	return s, s.Validate()
}
