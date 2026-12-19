package clipboard

import (
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	for _, s := range []string{"", "abc", "日本語の文字", "😀 emoji", "line\r\nbreak"} {
		got, err := DecodeText(EncodeText(s), 1<<20)
		if err != nil || got != s {
			t.Errorf("round trip %q = %q, %v", s, got, err)
		}
	}
	// stops at the first NUL; trailing bytes (GlobalSize rounding) are ignored
	b := append(EncodeText("ab"), 'x', 0, 'y')
	if got, err := DecodeText(b, 100); err != nil || got != "ab" {
		t.Fatalf("trailing data: %q, %v", got, err)
	}
	// unterminated data is accepted up to its end
	if got, _ := DecodeText([]byte{'h', 0, 'i', 0}, 100); got != "hi" {
		t.Fatalf("unterminated: %q", got)
	}
	if _, err := DecodeText(EncodeText(strings.Repeat("あ", 10)), 29); !errors.Is(err, ErrFormat) {
		t.Fatalf("over the limit: %v", err)
	}
	if got, _ := DecodeText([]byte{0x3d, 0xd8, 'a', 0}, 100); got != "\ufffda" {
		t.Fatalf("unpaired surrogate: %q", got)
	}
}

func TestHDROP(t *testing.T) {
	paths := []string{`C:\Users\u\Downloads\y2-remote\a.txt`, `C:\データ\写真.png`}
	b, err := EncodeHDROP(paths)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecodeHDROP(b, 20)
	if err != nil || !slices.Equal(got, paths) {
		t.Fatalf("round trip %q, %v", got, err)
	}
	if _, err := DecodeHDROP(b, 1); !errors.Is(err, ErrFormat) {
		t.Fatalf("maxFiles: %v", err)
	}
	if _, err := EncodeHDROP(nil); err == nil {
		t.Fatal("empty list encoded")
	}
	if _, err := EncodeHDROP([]string{"a\x00b"}); err == nil {
		t.Fatal("NUL in a path encoded")
	}
	hdr := func(off, wide uint32) []byte {
		h := make([]byte, 20)
		binary.LittleEndian.PutUint32(h[0:], off)
		binary.LittleEndian.PutUint32(h[16:], wide)
		return h
	}
	for name, d := range map[string][]byte{
		"short":          {1, 2, 3},
		"ansi":           append(hdr(20, 0), 'a', 0, 0),
		"offset too big": hdr(400, 1),
		"offset in hdr":  append(hdr(4, 1), 0, 0),
		"odd offset":     append(hdr(21, 1), 0, 'a', 0, 0, 0, 0, 0),
		"empty list":     append(hdr(20, 1), 0, 0),
		"not terminated": append(hdr(20, 1), 'a', 0, 0, 0, 'b', 0),
		"no data":        hdr(20, 1),
		"long path":      append(append(hdr(20, 1), make([]byte, 0)...), slices.Repeat([]byte{'a', 0}, MaxPath+1)...),
	} {
		if _, err := DecodeHDROP(d, 20); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestClassify(t *testing.T) {
	zero, one := uint32(0), uint32(1)
	for _, tc := range []struct {
		own, exclude bool
		history      *uint32
		wOwn, wSec   bool
	}{
		{false, false, nil, false, false},
		{true, true, &zero, true, false}, // our own writes carry the exclusion markers
		{false, true, nil, false, true},
		{false, false, &zero, false, true},
		{false, false, &one, false, false},
	} {
		o, s := Classify(tc.own, tc.exclude, tc.history)
		if o != tc.wOwn || s != tc.wSec {
			t.Errorf("Classify(%v, %v, %v) = %v, %v", tc.own, tc.exclude, tc.history, o, s)
		}
	}
}

func FuzzDecodeHDROP(f *testing.F) {
	b, _ := EncodeHDROP([]string{`C:\a`, `D:\b c`})
	f.Add(b)
	f.Fuzz(func(t *testing.T, d []byte) {
		paths, err := DecodeHDROP(d, 20)
		if err != nil {
			return
		}
		if len(paths) == 0 || len(paths) > 20 {
			t.Fatalf("%d paths", len(paths))
		}
		for _, p := range paths {
			if p == "" || strings.ContainsRune(p, 0) {
				t.Fatal("empty path or NUL accepted")
			}
		}
	})
}

func FuzzDecodeText(f *testing.F) {
	f.Add(EncodeText("abc"))
	f.Fuzz(func(t *testing.T, d []byte) {
		s, err := DecodeText(d, 64)
		if err == nil && len(s) > 64 {
			t.Fatalf("limit exceeded: %d", len(s))
		}
	})
}
