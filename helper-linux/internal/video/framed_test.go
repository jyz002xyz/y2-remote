package video

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
)

// framedRecord builds one --framed record (for tests).
func framedRecord(au []byte, pts uint64) []byte {
	b := make([]byte, framedHeader, framedHeader+len(au))
	copy(b, framedMagic[:])
	binary.BigEndian.PutUint32(b[4:], uint32(len(au)))
	binary.BigEndian.PutUint64(b[8:], pts)
	return append(b, au...)
}

func TestReadFramed(t *testing.T) {
	var in bytes.Buffer
	in.Write(framedRecord([]byte{1, 2, 3}, 33333))
	in.Write(framedRecord([]byte{4}, framedPTSNone))
	hdr := make([]byte, framedHeader)
	au, pts, err := readFramed(&in, hdr)
	if err != nil || !bytes.Equal(au, []byte{1, 2, 3}) || pts != 33333 {
		t.Fatalf("record 1: %v %v %v", au, pts, err)
	}
	au, pts, err = readFramed(&in, hdr)
	if err != nil || !bytes.Equal(au, []byte{4}) || pts != framedPTSNone {
		t.Fatalf("record 2: %v %v %v", au, pts, err)
	}
	if _, _, err := readFramed(&in, hdr); !errors.Is(err, io.EOF) {
		t.Fatalf("end: %v", err)
	}
}

func TestReadFramedBad(t *testing.T) {
	hdr := make([]byte, framedHeader)
	good := framedRecord([]byte{9, 9}, 1)
	badMagic := append([]byte{}, good...)
	badMagic[0] = 'X'
	zero := append([]byte{}, good[:framedHeader]...)
	binary.BigEndian.PutUint32(zero[4:], 0)
	big := append([]byte{}, good[:framedHeader]...)
	binary.BigEndian.PutUint32(big[4:], h264.MaxAU+1)
	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"magic", badMagic, ErrFramed},
		{"length 0", zero, ErrFramed},
		{"over the limit", big, ErrFramed},
		{"cut off in the header", good[:5], io.ErrUnexpectedEOF},
		{"cut off in the payload", good[:framedHeader+1], io.ErrUnexpectedEOF},
	}
	for _, c := range cases {
		if _, _, err := readFramed(bytes.NewReader(c.in), hdr); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func FuzzReadFramed(f *testing.F) {
	f.Add(framedRecord([]byte{0, 0, 0, 1, 9}, 0))
	f.Add([]byte("Y2AU\x00\x00\x00\x01"))
	f.Fuzz(func(t *testing.T, b []byte) {
		r := bytes.NewReader(b)
		hdr := make([]byte, framedHeader)
		for {
			au, _, err := readFramed(r, hdr)
			if err != nil {
				return
			}
			if len(au) == 0 || len(au) > h264.MaxAU {
				t.Fatalf("length %d", len(au))
			}
		}
	})
}

// PTS: keeps the differences of y2-capture's timestamps and keeps increasing across restarts and path switches
func TestPTSMapper(t *testing.T) {
	e := &Encoder{Params: Params{FPS: 30}}
	var m1 ptsMapper
	got := []uint64{m1.next(e, 5_000_000), m1.next(e, 5_010_000), m1.next(e, 5_110_000)}
	if got[0] != 0 || got[1] != 10_000 || got[2] != 110_000 {
		t.Fatalf("first start: %v", got)
	}
	// Restart (timestamps start from 0): continues from the previous run (one frame later)
	var m2 ptsMapper
	if p := m2.next(e, 0); p != 110_000+33_333 {
		t.Fatalf("second start: %d", p)
	}
	// Even if the timestamp goes backwards, the PTS is made larger than the previous one
	if p := m2.next(e, 0); p != 110_000+33_333+1 {
		t.Fatalf("backwards: %d", p)
	}
	// pipewiresrc path (no timestamps): one frame at a time
	var m3 ptsMapper
	if p := m3.next(e, framedPTSNone); p != 110_000+33_333+1+33_333 {
		t.Fatalf("no timestamps: %d", p)
	}
}
