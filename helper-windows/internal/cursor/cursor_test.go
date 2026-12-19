package cursor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"
)

func msg(typ uint32, body []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, typ)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(body)))
	return append(b, body...)
}

func u32s(v ...uint32) []byte {
	var b []byte
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return b
}

func shapeBody(id uint32, w, h, hx, hy uint16) []byte {
	b := binary.LittleEndian.AppendUint32(nil, id)
	for _, v := range []uint16{w, h, hx, hy} {
		b = binary.LittleEndian.AppendUint16(b, v)
	}
	return append(b, make([]byte, int(w)*int(h)*4)...)
}

func TestReadValid(t *testing.T) {
	neg := uint32(0xffffff00) // -256
	var in bytes.Buffer
	in.Write(msg(msgFormat, u32s(1920, 1080)))
	in.Write(msg(msgShape, shapeBody(7, 32, 32, 1, 2)))
	in.Write(msg(msgState, u32s(1, 7, 100, 200)))
	in.Write(msg(msgMonitor, u32s(neg, 0, 1920, 1080)))
	want := []Event{
		Format{1920, 1080},
		Shape{ID: 7, Width: 32, Height: 32, HotX: 1, HotY: 2},
		State{Visible: true, ShapeID: 7, X: 100, Y: 200},
		Monitor{Left: -256, Top: 0, Width: 1920, Height: 1080},
	}
	for i, w := range want {
		ev, err := Read(&in)
		if err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
		if s, ok := ev.(Shape); ok {
			if len(s.RGBA) != 32*32*4 {
				t.Fatalf("shape pixels %d", len(s.RGBA))
			}
			s.RGBA = nil
			ev = s
		}
		if ws, ok := w.(Shape); ok {
			if ev.(Shape).ID != ws.ID || ev.(Shape).Width != ws.Width || ev.(Shape).HotY != ws.HotY {
				t.Fatalf("message %d = %+v, want %+v", i, ev, w)
			}
			continue
		}
		if ev != w {
			t.Fatalf("message %d = %+v, want %+v", i, ev, w)
		}
	}
	if _, err := Read(&in); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

func TestReadRejects(t *testing.T) {
	for name, b := range map[string][]byte{
		"unknown type":      msg(9, nil),
		"format length":     msg(msgFormat, u32s(1)),
		"format zero":       msg(msgFormat, u32s(0, 10)),
		"format too large":  msg(msgFormat, u32s(9000, 10)),
		"state length":      msg(msgState, u32s(1, 2, 3)),
		"state visible 2":   msg(msgState, u32s(2, 1, 0, 0)),
		"state no shape":    msg(msgState, u32s(1, 0, 0, 0)),
		"state far away":    msg(msgState, u32s(0, 0, 70000, 0)),
		"shape too large":   msg(msgShape, shapeBody(1, 257, 1, 0, 0)),
		"shape id 0":        msg(msgShape, shapeBody(0, 1, 1, 0, 0)),
		"shape hotspot":     msg(msgShape, shapeBody(1, 4, 4, 5, 0)),
		"shape length":      msg(msgShape, shapeBody(1, 4, 4, 0, 0)[:20]),
		"shape huge length": append(u32s(msgShape, 1<<31), make([]byte, 12)...),
		"monitor length":    msg(msgMonitor, u32s(0, 0, 10)),
		"monitor zero":      msg(msgMonitor, u32s(0, 0, 0, 10)),
		"monitor off desk":  msg(msgMonitor, u32s(32000, 0, 1920, 1080)),
		"monitor too large": msg(msgMonitor, u32s(0, 0, 9000, 1080)),
		"monitor far left":  msg(msgMonitor, u32s(0xffff0000, 0, 100, 100)),
		"truncated header":  {1, 0, 0},
		"truncated body":    msg(msgFormat, u32s(10, 10))[:12],
	} {
		_, err := Read(bytes.NewReader(b))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !errors.Is(err, ErrBad) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func FuzzRead(f *testing.F) {
	f.Add(msg(msgFormat, u32s(1920, 1080)))
	f.Add(msg(msgShape, shapeBody(3, 2, 2, 0, 0)))
	f.Add(msg(msgState, u32s(1, 3, 5, 5)))
	f.Add(msg(msgMonitor, u32s(0, 0, 800, 600)))
	f.Fuzz(func(t *testing.T, b []byte) {
		r := bytes.NewReader(b)
		for i := 0; i < 16; i++ {
			ev, err := Read(r)
			if err != nil {
				return
			}
			if s, ok := ev.(Shape); ok {
				if len(s.RGBA) != s.Width*s.Height*4 {
					t.Fatal("shape length mismatch")
				}
				if _, err := ToIPC(s, 1920, 1080); err != nil {
					t.Fatalf("a valid shape could not be converted: %v", err)
				}
			}
		}
	})
}

func TestToIPC(t *testing.T) {
	px := make([]byte, 64*64*4)
	for i := 0; i < len(px); i += 4 {
		px[i], px[i+1], px[i+2], px[i+3] = 0x40, 0x20, 0x10, 0x80 // premultiplied
	}
	s, err := ToIPC(Shape{ID: 5, Width: 64, Height: 64, HotX: 3, HotY: 4, RGBA: px}, 1280, 720)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != 5 || s.Width != 64 || s.HotX != 3 || s.DispW != 64.0/1280 || s.DispH != 64.0/720 {
		t.Fatalf("shape %+v", s)
	}
	if _, err := ToIPC(Shape{ID: 5, Width: 2, Height: 2, RGBA: px[:4]}, 1280, 720); err == nil {
		t.Fatal("short pixels accepted")
	}
	if _, err := ToIPC(Shape{ID: 5, Width: 2, Height: 2, RGBA: px[:16]}, 0, 720); err == nil {
		t.Fatal("unknown frame size accepted")
	}
}

func TestStateAndHostMoves(t *testing.T) {
	now := time.Unix(1000, 0)
	var hm HostMoves
	hm.now = func() time.Time { return now }
	if !hm.Moved(10, 10, 100, 100) {
		t.Fatal("nothing injected yet but not host-moved")
	}
	hm.Injected(0.1, 0.1)
	if hm.Moved(11, 10, 100, 100) {
		t.Fatal("position near an injected one counted as a host move")
	}
	if !hm.Moved(50, 50, 100, 100) {
		t.Fatal("far position not counted as a host move")
	}
	now = now.Add(2 * time.Second)
	if !hm.Moved(10, 10, 100, 100) {
		t.Fatal("old injected position still counted")
	}
	st := StateToIPC(State{Visible: true, ShapeID: 9, X: 200, Y: -5}, 100, 100, true)
	if !st.Visible || st.ID != 9 || st.X != 1 || st.Y != 0 || !st.HostMoved {
		t.Fatalf("state %+v", st)
	}
	if err := st.Validate(); err != nil {
		t.Fatal(err)
	}
	hidden := StateToIPC(State{Visible: true, ShapeID: 0}, 100, 100, true)
	if hidden.Visible || hidden.HostMoved || hidden.Validate() != nil {
		t.Fatalf("hidden state %+v", hidden)
	}
}
