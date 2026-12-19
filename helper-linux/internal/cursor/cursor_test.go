package cursor

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func msg(typ uint32, body ...any) []byte {
	var b bytes.Buffer
	for _, v := range body {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, typ)
	_ = binary.Write(&out, binary.LittleEndian, uint32(b.Len()))
	out.Write(b.Bytes())
	return out.Bytes()
}

func TestReadAll(t *testing.T) {
	px := make([]byte, 2*3*4)
	px[0] = 9
	var in bytes.Buffer
	in.Write(msg(1, uint32(1280), uint32(720)))
	in.Write(msg(2, uint32(77), uint16(2), uint16(3), uint16(1), uint16(2), px))
	in.Write(msg(3, uint32(1), uint32(77), int32(-5), int32(700)))
	in.Write(msg(3, uint32(0), uint32(0), int32(10), int32(10)))
	want := []Event{
		Format{1280, 720},
		Shape{ID: 77, Width: 2, Height: 3, HotX: 1, HotY: 2, RGBA: px},
		State{Visible: true, ShapeID: 77, X: -5, Y: 700},
		State{Visible: false, X: 10, Y: 10},
	}
	for i, w := range want {
		e, err := Read(&in)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if s, ok := w.(Shape); ok {
			g := e.(Shape)
			if g.ID != s.ID || g.Width != s.Width || g.HotY != s.HotY || !bytes.Equal(g.RGBA, s.RGBA) {
				t.Fatalf("%d: %+v", i, g)
			}
			continue
		}
		if e != w {
			t.Fatalf("%d: got %+v want %+v", i, e, w)
		}
	}
	if _, err := Read(&in); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

func TestReadBad(t *testing.T) {
	px := make([]byte, 2*2*4)
	cases := map[string][]byte{
		"unknown type":              msg(9, uint32(1)),
		"FORMAT length":             msg(1, uint32(1)),
		"FORMAT 0":                  msg(1, uint32(0), uint32(720)),
		"FORMAT too large":          msg(1, uint32(9000), uint32(720)),
		"STATE length":              msg(3, uint32(1), uint32(1), int32(0)),
		"STATE visible 2":           msg(3, uint32(2), uint32(1), int32(0), int32(0)),
		"STATE visible w/o shape":   msg(3, uint32(1), uint32(0), int32(0), int32(0)),
		"STATE position out of rng": msg(3, uint32(1), uint32(1), int32(70000), int32(0)),
		"SHAPE ID 0":                msg(2, uint32(0), uint16(2), uint16(2), uint16(0), uint16(0), px),
		"SHAPE size 0":              msg(2, uint32(1), uint16(0), uint16(2), uint16(0), uint16(0)),
		"SHAPE too large":           msg(2, uint32(1), uint16(385), uint16(1), uint16(0), uint16(0), make([]byte, 385*4)),
		"SHAPE hotspot outside":     msg(2, uint32(1), uint16(2), uint16(2), uint16(3), uint16(0), px),
		"SHAPE length mismatch":     msg(2, uint32(1), uint16(2), uint16(2), uint16(0), uint16(0), px[:12]),
	}
	for name, b := range cases {
		if _, err := Read(bytes.NewReader(b)); !errors.Is(err, ErrBad) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Ends midway
	full := msg(3, uint32(1), uint32(1), int32(0), int32(0))
	if _, err := Read(bytes.NewReader(full[:12])); err != io.ErrUnexpectedEOF {
		t.Errorf("midway: %v", err)
	}
	// Even with a huge declared length, nothing is allocated up front (rejected by the length limit)
	huge := msg(2, uint32(1))
	binary.LittleEndian.PutUint32(huge[4:], 0xffffffff)
	if _, err := Read(bytes.NewReader(huge)); !errors.Is(err, ErrBad) {
		t.Errorf("huge length: %v", err)
	}
}

// FuzzRead: for any input, it does not panic and does not return out-of-range values
func FuzzRead(f *testing.F) {
	f.Add(msg(1, uint32(1280), uint32(720)))
	f.Add(msg(2, uint32(77), uint16(2), uint16(2), uint16(1), uint16(1), make([]byte, 16)))
	f.Add(msg(3, uint32(1), uint32(77), int32(1), int32(2)))
	f.Fuzz(func(t *testing.T, b []byte) {
		r := bytes.NewReader(b)
		for range 64 {
			e, err := Read(r)
			if err != nil {
				return
			}
			switch v := e.(type) {
			case Shape:
				if len(v.RGBA) != v.Width*v.Height*4 || v.Width > MaxShapeSize || v.ID == 0 {
					t.Fatalf("%+v", v)
				}
			case State:
				if v.Visible && v.ShapeID == 0 {
					t.Fatal("visible without a shape")
				}
			}
		}
	})
}
