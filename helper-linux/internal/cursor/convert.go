package cursor

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// ToIPC converts a y2-capture shape (RGBA, premultiplied alpha) to an IPC CURSOR_SHAPE (PNG, straight alpha).
// streamW and streamH are the original video size reported by y2-capture (Format).
//
// If the shape is larger than ipc.MaxCursorSize, or the PNG exceeds ipc.MaxCursorPNG, it is halved repeatedly.
// Even when scaled down, the display size (DispW, DispH) stays that of the original shape (the client stretches it).
func ToIPC(s Shape, streamW, streamH int) (*ipc.CursorShape, error) {
	if streamW < 1 || streamH < 1 || streamW > MaxStreamSize || streamH > MaxStreamSize {
		return nil, errors.New("video size unknown")
	}
	if s.ID == 0 || s.Width < 1 || s.Height < 1 || s.Width > MaxShapeSize || s.Height > MaxShapeSize ||
		len(s.RGBA) != s.Width*s.Height*4 || s.HotX < 0 || s.HotY < 0 || s.HotX > s.Width || s.HotY > s.Height {
		return nil, errors.New("invalid shape")
	}
	dispW := float32(s.Width) / float32(streamW)
	dispH := float32(s.Height) / float32(streamH)
	if dispW > 1 {
		dispW = 1
	}
	if dispH > 1 {
		dispH = 1
	}
	img := unpremultiply(s.RGBA, s.Width, s.Height)
	hx, hy := s.HotX, s.HotY
	for {
		w, h := img.Rect.Dx(), img.Rect.Dy()
		if w <= ipc.MaxCursorSize && h <= ipc.MaxCursorSize {
			var buf bytes.Buffer
			enc := png.Encoder{CompressionLevel: png.BestCompression}
			if err := enc.Encode(&buf, img); err != nil {
				return nil, err
			}
			if buf.Len() <= ipc.MaxCursorPNG {
				out := &ipc.CursorShape{ID: s.ID, Width: uint16(w), Height: uint16(h), HotX: uint16(hx), HotY: uint16(hy),
					DispW: dispW, DispH: dispH, PNG: buf.Bytes()}
				return out, out.Validate()
			}
		}
		if w < 16 || h < 16 {
			return nil, errors.New("PNG does not fit within the limit even after scaling the shape down")
		}
		img = halve(img)
		hx, hy = min(hx/2, img.Rect.Dx()), min(hy/2, img.Rect.Dy())
	}
}

// unpremultiply converts premultiplied RGBA to straight-alpha RGBA (image.NRGBA).
func unpremultiply(p []byte, w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i+3 < len(p); i += 4 {
		a := p[i+3]
		o := img.Pix[i : i+4 : i+4]
		o[3] = a
		if a == 0 {
			continue // the color has no meaning (left as 0)
		}
		for c := 0; c < 3; c++ {
			v := (int(p[i+c])*255 + int(a)/2) / int(a)
			o[c] = uint8(min(v, 255)) // values invalid for premultiplied data (color > alpha) are clamped to 255
		}
	}
	return img
}

// halve averages 2x2 pixels weighted by alpha and halves the width and height (rounding up).
func halve(src *image.NRGBA) *image.NRGBA {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	dw, dh := (sw+1)/2, (sh+1)/2
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sum [3]int
			var sa, n int
			for dy := 0; dy < 2; dy++ {
				for dx := 0; dx < 2; dx++ {
					sx, sy := 2*x+dx, 2*y+dy
					if sx >= sw || sy >= sh {
						continue
					}
					o := src.PixOffset(sx, sy)
					a := int(src.Pix[o+3])
					for c := 0; c < 3; c++ {
						sum[c] += int(src.Pix[o+c]) * a
					}
					sa += a
					n++
				}
			}
			o := dst.PixOffset(x, y)
			if sa > 0 {
				for c := 0; c < 3; c++ {
					dst.Pix[o+c] = uint8(sum[c] / sa)
				}
			}
			dst.Pix[o+3] = uint8(sa / n)
		}
	}
	return dst
}

// HostMoves remembers the pointer positions injected by the helper and decides whether a cursor position comes from a
// move on the host side. If it is close to any injected position (within the last hostMoveWindow), the move is
// considered to come from injection. Screen capture has latency, so it is compared with any recent point rather than
// only the last one.
type HostMoves struct {
	mu  sync.Mutex
	pts [hostMovePoints]movePoint
	n   int // number of points written (pts is a ring)
	now func() time.Time
}

type movePoint struct {
	x, y float32
	t    time.Time
}

const (
	hostMovePoints = 64
	hostMoveWindow = time.Second
	// HostMoveTolerance is the distance (video pixels) considered the same as an injected position. It absorbs
	// coordinate rounding and scaling errors
	HostMoveTolerance = 3
)

// Injected records an injected position (normalized coordinates).
func (h *HostMoves) Injected(x, y float32) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pts[h.n%hostMovePoints] = movePoint{x, y, h.clock()}
	h.n++
}

func (h *HostMoves) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// Moved reports whether the video pixel position (px, py) (video size w x hgt) is away from every recently injected
// position. Returns true (a host-side position) if nothing has been injected yet.
func (h *HostMoves) Moved(px, py, w, hgt int) bool {
	if w < 1 || hgt < 1 {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.clock()
	k := min(h.n, hostMovePoints)
	for i := 0; i < k; i++ {
		p := h.pts[(h.n-1-i)%hostMovePoints]
		if now.Sub(p.t) > hostMoveWindow {
			break // iterating from the newest, so the rest are even older
		}
		dx := float32(px) - p.x*float32(w)
		dy := float32(py) - p.y*float32(hgt)
		if dx*dx+dy*dy <= HostMoveTolerance*HostMoveTolerance {
			return false
		}
	}
	return true
}

// StateToIPC converts a y2-capture state to an IPC CURSOR_STATE. The position is in normalized coordinates relative
// to the video (clamped to 0..1).
func StateToIPC(s State, w, h int, hostMoved bool) *ipc.CursorState {
	clamp := func(v, n int) float32 {
		if n < 1 {
			return 0
		}
		f := float32(v) / float32(n)
		return max(0, min(f, 1))
	}
	out := &ipc.CursorState{X: clamp(s.X, w), Y: clamp(s.Y, h)}
	if s.Visible && s.ShapeID != 0 {
		out.Visible = true
		out.ID = s.ShapeID
		out.HostMoved = hostMoved
	}
	return out
}
