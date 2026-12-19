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
		// premultiplied
		p[i], p[i+1], p[i+2], p[i+3] = byte(int(r)*int(a)/255), byte(int(g)*int(a)/255), byte(int(b)*int(a)/255), a
	}
	return Shape{ID: 9, Width: w, Height: h, HotX: w / 2, HotY: h / 2, RGBA: p}
}

func TestToIPCUnpremultiplies(t *testing.T) {
	s := solidShape(24, 24, 200, 100, 50, 128)
	s.RGBA[4*5+3] = 0 // transparent pixel
	out, err := ToIPC(s, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	if out.Width != 24 || out.Height != 24 || out.HotX != 12 || out.ID != 9 {
		t.Fatalf("%+v", out)
	}
	if out.DispW != 24.0/1280 || out.DispH != 24.0/720 {
		t.Fatalf("display size %vx%v", out.DispW, out.DispH)
	}
	img, err := png.Decode(bytes.NewReader(out.PNG))
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, a := img.At(0, 0).RGBA() // returned as 16-bit premultiplied
	if a>>8 != 128 {
		t.Fatalf("alpha %d", a>>8)
	}
	// Un-premultiplied values (error up to 2)
	nr, ng, nb := r*0xffff/a>>8, g*0xffff/a>>8, b*0xffff/a>>8
	if d(nr, 200) > 2 || d(ng, 100) > 2 || d(nb, 50) > 2 {
		t.Fatalf("color %d,%d,%d (want 200,100,50)", nr, ng, nb)
	}
	if _, _, _, a := img.At(5, 0).RGBA(); a != 0 {
		t.Fatal("transparent pixel is not transparent")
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
		t.Fatalf("scaled result %dx%d hot %d,%d", out.Width, out.Height, out.HotX, out.HotY)
	}
	if out.DispW != float32(MaxShapeSize)/1920 {
		t.Fatalf("display size must stay that of the original shape: %v", out.DispW)
	}
}

// A noise image has a large PNG, so it is scaled down until it fits the limit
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
		t.Fatalf("%d bytes, %dx%d", len(out.PNG), out.Width, out.Height)
	}
	if err := out.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestToIPCRejects(t *testing.T) {
	good := solidShape(4, 4, 1, 2, 3, 255)
	for name, f := range map[string]func(*Shape){
		"id 0":             func(s *Shape) { s.ID = 0 },
		"length":           func(s *Shape) { s.RGBA = s.RGBA[:10] },
		"hotspot":          func(s *Shape) { s.HotX = 5 },
		"negative hotspot": func(s *Shape) { s.HotY = -1 },
		"too large":        func(s *Shape) { s.Width = MaxShapeSize + 1 },
	} {
		s := good
		s.RGBA = append([]byte(nil), good.RGBA...)
		f(&s)
		if _, err := ToIPC(s, 1280, 720); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ToIPC(good, 0, 720); err == nil {
		t.Error("video size 0 was accepted")
	}
	// Values invalid for premultiplied data (color > alpha) do not crash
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
		t.Fatal("with nothing injected, the position is a host-side one")
	}
	h.Injected(0.5, 0.5) // 640,360
	if h.Moved(641, 362, 1280, 720) {
		t.Fatal("near an injected position, the move comes from injection")
	}
	if !h.Moved(650, 360, 1280, 720) {
		t.Fatal("a distant position is a host-side move")
	}
	// Capture latency: a position injected a little earlier still counts as injection
	for i := 1; i <= 10; i++ {
		now = now.Add(10 * time.Millisecond)
		h.Injected(0.5+float32(i)/100, 0.5)
	}
	if h.Moved(640+64, 360, 1280, 720) {
		t.Fatal("a recently injected intermediate position counts as injection")
	}
	// Old injections are not counted
	now = now.Add(2 * time.Second)
	if !h.Moved(640, 360, 1280, 720) {
		t.Fatal("injections older than 1 second must not count")
	}
	// Writing past the ring size does not crash
	for i := 0; i < 200; i++ {
		h.Injected(0.1, 0.1)
	}
	if h.Moved(128, 72, 1280, 720) {
		t.Fatal("latest injection")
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
