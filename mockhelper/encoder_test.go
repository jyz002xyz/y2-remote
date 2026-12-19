package main

import (
	"bytes"
	"testing"
)

func TestAUSplitter(t *testing.T) {
	aud := []byte{0, 0, 0, 1, 0x09, 0xf0}
	sps := []byte{0, 0, 0, 1, 0x67, 1, 2}
	idr := []byte{0, 0, 1, 0x65, 3, 4, 5}
	p := []byte{0, 0, 1, 0x41, 6, 7}
	au1 := bytes.Join([][]byte{aud, sps, idr}, nil)
	au2 := bytes.Join([][]byte{aud, p}, nil)
	au3 := bytes.Join([][]byte{aud, p}, nil)
	stream := bytes.Join([][]byte{au1, au2, au3}, nil)

	// The result must be the same whether the data is fed one byte at a time or all at once
	for _, chunk := range []int{1, 3, len(stream)} {
		var got [][]byte
		s := &auSplitter{}
		for i := 0; i < len(stream); i += chunk {
			end := min(i+chunk, len(stream))
			s.push(stream[i:end], func(au []byte) { got = append(got, au) })
		}
		// The last AU is not complete until the next AUD arrives
		if len(got) != 2 || !bytes.Equal(got[0], au1) || !bytes.Equal(got[1], au2) {
			t.Fatalf("chunk=%d: got %x", chunk, got)
		}
		if !hasIDR(got[0]) || hasIDR(got[1]) {
			t.Fatalf("chunk=%d: wrong IDR detection", chunk)
		}
	}
}

func TestLevel(t *testing.T) {
	if l := (VideoParams{1280, 720, 30}).level(); l != "3.1" {
		t.Fatal(l)
	}
	if l := (VideoParams{1920, 1080, 30}).level(); l != "4.1" {
		t.Fatal(l)
	}
}
