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

// ToIPC は y2-capture の形（RGBA、アルファ乗算済み）を IPC の CURSOR_SHAPE（PNG、アルファは乗算しない）にする。
// streamW・streamH は y2-capture が知らせた映像の元の大きさ（Format）。
//
// 形が ipc.MaxCursorSize より大きいとき、または PNG が ipc.MaxCursorPNG を超えるときは、半分ずつ縮小する。
// 縮小しても、表示の大きさ（DispW・DispH）は元の形の大きさのまま（クライアントは引き伸ばして描く）。
func ToIPC(s Shape, streamW, streamH int) (*ipc.CursorShape, error) {
	if streamW < 1 || streamH < 1 || streamW > MaxStreamSize || streamH > MaxStreamSize {
		return nil, errors.New("映像の大きさが分かりません")
	}
	if s.ID == 0 || s.Width < 1 || s.Height < 1 || s.Width > MaxShapeSize || s.Height > MaxShapeSize ||
		len(s.RGBA) != s.Width*s.Height*4 || s.HotX < 0 || s.HotY < 0 || s.HotX > s.Width || s.HotY > s.Height {
		return nil, errors.New("形が不正です")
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
			return nil, errors.New("形を小さくしても PNG が上限に収まりません")
		}
		img = halve(img)
		hx, hy = min(hx/2, img.Rect.Dx()), min(hy/2, img.Rect.Dy())
	}
}

// unpremultiply は乗算済みの RGBA を、乗算しない RGBA（image.NRGBA）にする。
func unpremultiply(p []byte, w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i+3 < len(p); i += 4 {
		a := p[i+3]
		o := img.Pix[i : i+4 : i+4]
		o[3] = a
		if a == 0 {
			continue // 色は意味を持たない（0 にしておく）
		}
		for c := 0; c < 3; c++ {
			v := (int(p[i+c])*255 + int(a)/2) / int(a)
			o[c] = uint8(min(v, 255)) // 乗算済みとして不正な値（色 > アルファ）は 255 に収める
		}
	}
	return img
}

// halve は 2×2 の画素をアルファで重み付けして平均し、幅と高さを半分（切り上げ）にする。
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

// HostMoves は、ヘルパーが注入したポインタの位置を覚えておき、カーソルの位置がホスト側で動いたものかを判断する。
// 注入した位置（最近 hostMoveWindow のもの）のどれかに近ければ、注入による動きとみなす。
// 画面の取得には遅れがあるので、最後の 1 点ではなく、最近の点のどれかと比べる。
type HostMoves struct {
	mu  sync.Mutex
	pts [hostMovePoints]movePoint
	n   int // 書いた点の数（pts は輪）
	now func() time.Time
}

type movePoint struct {
	x, y float32
	t    time.Time
}

const (
	hostMovePoints = 64
	hostMoveWindow = time.Second
	// HostMoveTolerance は注入した位置と同じとみなす距離（映像の画素）。座標の丸めと拡大縮小の誤差を吸収する
	HostMoveTolerance = 3
)

// Injected は注入した位置（正規化座標）を記録する。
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

// Moved は、映像の画素の位置 (px, py)（映像の大きさ w×h）が、最近注入したどの位置とも離れているかを返す。
// まだ何も注入していなければ true（ホスト側の位置）。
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
			break // 新しいものから見ているので、以降はもっと古い
		}
		dx := float32(px) - p.x*float32(w)
		dy := float32(py) - p.y*float32(hgt)
		if dx*dx+dy*dy <= HostMoveTolerance*HostMoveTolerance {
			return false
		}
	}
	return true
}

// StateToIPC は y2-capture の状態を IPC の CURSOR_STATE にする。位置は映像に対する正規化座標（0..1 に収める）。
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
