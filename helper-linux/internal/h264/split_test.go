package h264

import (
	"bytes"
	"testing"
)

func nal(typ byte, firstMB0 bool, body ...byte) []byte {
	b := []byte{0, 0, 0, 1, 0x60 | typ}
	if typ == 1 || typ == 5 {
		if firstMB0 {
			b = append(b, 0x88) // 先頭のビットが 1 → first_mb_in_slice = 0
		} else {
			b = append(b, 0x2a) // 先頭のビットが 0 → first_mb_in_slice > 0
		}
	}
	return append(b, body...)
}

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// splitAll はストリームを chunk バイトずつ Push し、最後に Flush した結果を返す。
func splitAll(stream []byte, chunk int) [][]byte {
	var s Splitter
	var out [][]byte
	emit := func(au []byte) { out = append(out, au) }
	for i := 0; i < len(stream); i += chunk {
		s.Push(stream[i:min(i+chunk, len(stream))], emit)
	}
	s.Flush(emit)
	return out
}

func TestSplitWithoutAUD(t *testing.T) {
	// SPS PPS IDR(2 スライス) | P | P(2 スライス) | SPS PPS IDR
	au1 := cat(nal(7, false, 1, 2), nal(8, false, 3), nal(5, true, 4, 5), nal(5, false, 6))
	au2 := cat(nal(1, true, 7, 8, 9))
	au3 := cat(nal(1, true, 10), nal(1, false, 11))
	au4 := cat(nal(7, false, 1), nal(8, false, 2), nal(5, true, 3))
	stream := cat(au1, au2, au3, au4)
	for _, chunk := range []int{1, 2, 3, 5, 7, 64, len(stream)} {
		got := splitAll(stream, chunk)
		want := [][]byte{au1, au2, au3, au4}
		if len(got) != len(want) {
			t.Fatalf("chunk=%d: %d 個に分かれた（想定 %d）", chunk, len(got), len(want))
		}
		for i := range want {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("chunk=%d: %d 番目が違う\n got %x\nwant %x", chunk, i, got[i], want[i])
			}
		}
	}
}

func TestSplitWithAUDAndSEI(t *testing.T) {
	au1 := cat(nal(9, false, 0x10), nal(7, false, 1), nal(8, false, 2), nal(6, false, 5, 5), nal(5, true, 3))
	au2 := cat(nal(9, false, 0x30), nal(1, true, 4))
	au3 := cat(nal(9, false, 0x30), nal(1, true, 5))
	stream := cat(au1, au2, au3)
	got := splitAll(stream, 4)
	if len(got) != 3 || !bytes.Equal(got[0], au1) || !bytes.Equal(got[1], au2) || !bytes.Equal(got[2], au3) {
		t.Fatalf("分割が違う: %d 個", len(got))
	}
}

func TestThreeByteStartCode(t *testing.T) {
	au1 := []byte{0, 0, 1, 0x67, 1, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x65, 0x88, 3}
	au2 := []byte{0, 0, 1, 0x41, 0x88, 4}
	got := splitAll(cat(au1, au2), 1)
	if len(got) != 2 || !bytes.Equal(got[0], au1) || !bytes.Equal(got[1], au2) {
		t.Fatalf("3 バイトのスタートコードで分割できない: %x", got)
	}
}

func TestHasIDRAndParameterSets(t *testing.T) {
	idr := cat(nal(7, false, 1), nal(8, false, 2), nal(5, true, 3))
	p := nal(1, true, 4)
	if !HasIDR(idr) || HasIDR(p) {
		t.Fatal("HasIDR が違う")
	}
	if !HasParameterSets(idr) || HasParameterSets(p) || HasParameterSets(nal(7, false, 1)) {
		t.Fatal("HasParameterSets が違う")
	}
}

func TestOversizedDropped(t *testing.T) {
	var s Splitter
	n := 0
	big := make([]byte, MaxAU+10) // スタートコードのない巨大なデータ
	big[0], big[1], big[2], big[3], big[4] = 0, 0, 1, 0x65, 0x88
	s.Push(big, func([]byte) { n++ })
	if n != 0 || s.Dropped() != 1 {
		t.Fatalf("巨大なデータは捨てるはず: emit=%d dropped=%d", n, s.Dropped())
	}
}
