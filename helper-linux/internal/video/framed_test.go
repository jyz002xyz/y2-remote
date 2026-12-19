package video

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
)

// framedRecord は --framed の 1 件を作る（試験用）。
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
		t.Fatalf("1 件目: %v %v %v", au, pts, err)
	}
	au, pts, err = readFramed(&in, hdr)
	if err != nil || !bytes.Equal(au, []byte{4}) || pts != framedPTSNone {
		t.Fatalf("2 件目: %v %v %v", au, pts, err)
	}
	if _, _, err := readFramed(&in, hdr); !errors.Is(err, io.EOF) {
		t.Fatalf("終わり: %v", err)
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
		{"頭の印", badMagic, ErrFramed},
		{"長さ 0", zero, ErrFramed},
		{"上限超え", big, ErrFramed},
		{"頭の途中で切れる", good[:5], io.ErrUnexpectedEOF},
		{"中身の途中で切れる", good[:framedHeader+1], io.ErrUnexpectedEOF},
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
				t.Fatalf("長さ %d", len(au))
			}
		}
	})
}

// PTS：y2-capture の時刻の差を保ち、起動し直しや経路の切り替えをまたいでも増え続ける
func TestPTSMapper(t *testing.T) {
	e := &Encoder{Params: Params{FPS: 30}}
	var m1 ptsMapper
	got := []uint64{m1.next(e, 5_000_000), m1.next(e, 5_010_000), m1.next(e, 5_110_000)}
	if got[0] != 0 || got[1] != 10_000 || got[2] != 110_000 {
		t.Fatalf("1 回目の起動: %v", got)
	}
	// 起動し直し（時刻は 0 から）：前の続き（1 フレーム後）から
	var m2 ptsMapper
	if p := m2.next(e, 0); p != 110_000+33_333 {
		t.Fatalf("2 回目の起動: %d", p)
	}
	// 時刻が逆行しても、前より大きくする
	if p := m2.next(e, 0); p != 110_000+33_333+1 {
		t.Fatalf("逆行: %d", p)
	}
	// pipewiresrc の経路（時刻なし）：1 フレームずつ
	var m3 ptsMapper
	if p := m3.next(e, framedPTSNone); p != 110_000+33_333+1+33_333 {
		t.Fatalf("時刻なし: %d", p)
	}
}
