package cursor

import (
	"bytes"
	"image/png"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func solidShape(w, h int, r, g, b, a byte) Shape {
	p := make([]byte, w*h*4)
	for i := 0; i < len(p); i += 4 {
		// 乗算済み
		p[i], p[i+1], p[i+2], p[i+3] = byte(int(r)*int(a)/255), byte(int(g)*int(a)/255), byte(int(b)*int(a)/255), a
	}
	return Shape{ID: 9, Width: w, Height: h, HotX: w / 2, HotY: h / 2, RGBA: p}
}

func TestToIPCUnpremultiplies(t *testing.T) {
	s := solidShape(24, 24, 200, 100, 50, 128)
	s.RGBA[4*5+3] = 0 // 透明な画素
	out, err := ToIPC(s, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	if out.Width != 24 || out.Height != 24 || out.HotX != 12 || out.ID != 9 {
		t.Fatalf("%+v", out)
	}
	if out.DispW != 24.0/1280 || out.DispH != 24.0/720 {
		t.Fatalf("表示の大きさ %v×%v", out.DispW, out.DispH)
	}
	img, err := png.Decode(bytes.NewReader(out.PNG))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, a := img.At(0, 0).RGBA() // 16 ビットの乗算済みで返る
	if a>>8 != 128 {
		t.Fatalf("アルファ %d", a>>8)
	}
	// 乗算を戻した値（誤差 2 まで）
	nr, ng, nb := r*0xffff/a>>8, g*0xffff/a>>8, b*0xffff/a>>8
	if d(nr, 200) > 2 || d(ng, 100) > 2 || d(nb, 50) > 2 {
		t.Fatalf("色 %d,%d,%d（期待 200,100,50）", nr, ng, nb)
	}
	if _, _, _, a := img.At(5, 0).RGBA(); a != 0 {
		t.Fatal("透明な画素が透明ではありません")
	}
}

func d(a uint32, b int) int {
	x := int(a) - b
	if x < 0 {
		return -x
	}
	return x
}

func TestToIPCDownscalesLarge(t *testing.T) {
	s := solidShape(MaxShapeSize, MaxShapeSize, 255, 255, 255, 255)
	s.HotX, s.HotY = 383, 1
	out, err := ToIPC(s, 1920, 1080)
	if err != nil {
		t.Fatal(err)
	}
	if out.Width != 192 || out.Height != 192 || out.HotX != 191 || out.HotY != 0 {
		t.Fatalf("縮小の結果 %dx%d hot %d,%d", out.Width, out.Height, out.HotX, out.HotY)
	}
	if out.DispW != float32(MaxShapeSize)/1920 {
		t.Fatalf("表示の大きさは元の形のまま: %v", out.DispW)
	}
}

// 雑音の画像は PNG が大きいので、上限に収まるまで縮小する
func TestToIPCDownscalesUntilPNGFits(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	s := Shape{ID: 5, Width: 256, Height: 256, RGBA: make([]byte, 256*256*4)}
	for i := 0; i < len(s.RGBA); i += 4 {
		a := byte(rng.IntN(256))
		s.RGBA[i+3] = a
		for c := 0; c < 3; c++ {
			s.RGBA[i+c] = byte(rng.IntN(int(a) + 1))
		}
	}
	out, err := ToIPC(s, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.PNG) > ipc.MaxCursorPNG || out.Width >= 256 {
		t.Fatalf("%d bytes、%dx%d", len(out.PNG), out.Width, out.Height)
	}
	if err := out.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestToIPCRejects(t *testing.T) {
	good := solidShape(4, 4, 1, 2, 3, 255)
	for name, f := range map[string]func(*Shape){
		"id 0":      func(s *Shape) { s.ID = 0 },
		"長さ":        func(s *Shape) { s.RGBA = s.RGBA[:10] },
		"ホットスポット":   func(s *Shape) { s.HotX = 5 },
		"負のホットスポット": func(s *Shape) { s.HotY = -1 },
		"大きすぎる":     func(s *Shape) { s.Width = MaxShapeSize + 1 },
	} {
		s := good
		s.RGBA = append([]byte(nil), good.RGBA...)
		f(&s)
		if _, err := ToIPC(s, 1280, 720); err == nil {
			t.Errorf("%s: 受理されました", name)
		}
	}
	if _, err := ToIPC(good, 0, 720); err == nil {
		t.Error("映像の大きさ 0 が受理されました")
	}
	// 乗算済みとして不正な値（色 > アルファ）でも落ちない
	bad := solidShape(4, 4, 0, 0, 0, 10)
	bad.RGBA[0] = 255
	if _, err := ToIPC(bad, 1280, 720); err != nil {
		t.Fatal(err)
	}
}

func TestHostMoves(t *testing.T) {
	now := time.Unix(100, 0)
	h := &HostMoves{now: func() time.Time { return now }}
	if !h.Moved(10, 10, 1280, 720) {
		t.Fatal("何も注入していなければホスト側の位置")
	}
	h.Injected(0.5, 0.5) // 640,360
	if h.Moved(641, 362, 1280, 720) {
		t.Fatal("注入した位置の近くは注入による動き")
	}
	if !h.Moved(650, 360, 1280, 720) {
		t.Fatal("離れた位置はホスト側の動き")
	}
	// 取得の遅れ：少し前に注入した位置でも注入による動き
	for i := 1; i <= 10; i++ {
		now = now.Add(10 * time.Millisecond)
		h.Injected(0.5+float32(i)/100, 0.5)
	}
	if h.Moved(640+64, 360, 1280, 720) {
		t.Fatal("最近注入した途中の位置は注入による動き")
	}
	// 古い注入は数えない
	now = now.Add(2 * time.Second)
	if !h.Moved(640, 360, 1280, 720) {
		t.Fatal("1 秒より前の注入は数えない")
	}
	// 輪を超えて書いても落ちない
	for i := 0; i < 200; i++ {
		h.Injected(0.1, 0.1)
	}
	if h.Moved(128, 72, 1280, 720) {
		t.Fatal("最新の注入")
	}
}

func TestStateToIPC(t *testing.T) {
	s := StateToIPC(State{Visible: true, ShapeID: 3, X: 640, Y: 800}, 1280, 720, true)
	if !s.Visible || s.ID != 3 || s.X != 0.5 || s.Y != 1 || !s.HostMoved {
		t.Fatalf("%+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s = StateToIPC(State{X: -5, Y: 10}, 1280, 720, true)
	if s.Visible || s.ID != 0 || s.X != 0 || s.HostMoved {
		t.Fatalf("%+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}
