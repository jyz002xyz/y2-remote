package h264

import (
	"bytes"
	"errors"
	"testing"
)

func TestCheck(t *testing.T) {
	idr := []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88, 0x84}
	if err := Check(idr); err != nil {
		t.Fatalf("valid IDR access unit rejected: %v", err)
	}
	if !HasIDR(idr) || !HasParameterSets(idr) {
		t.Fatal("IDR access unit not recognized")
	}
	p := []byte{0, 0, 1, 0x41, 0x9a, 0x02}
	if err := Check(p); err != nil || HasIDR(p) || HasParameterSets(p) {
		t.Fatalf("P slice: err=%v idr=%v", err, HasIDR(p))
	}
	for name, au := range map[string][]byte{
		"empty":              {},
		"no start code":      {0x65, 0x88},
		"only a start code":  {0, 0, 1},
		"empty NAL":          {0, 0, 1, 0, 0, 1, 0x65, 0x88},
		"forbidden bit":      {0, 0, 1, 0xe5, 0x88},
		"no slice":           {0, 0, 1, 0x67, 0x42, 0, 0, 1, 0x68, 0xce},
		"start code at end":  {0, 0, 1, 0x65, 0x88, 0, 0, 1},
		"too large":          append([]byte{0, 0, 1, 0x65}, make([]byte, MaxAU)...),
		"leading junk":       {0x12, 0, 0, 1, 0x65, 0x88},
		"two-byte zero only": {0, 0},
	} {
		if err := Check(au); !errors.Is(err, ErrBadAU) {
			t.Errorf("%s: Check = %v, want ErrBadAU", name, err)
		}
	}
}

func FuzzCheck(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0x65, 0x88})
	f.Add([]byte{0, 0, 1, 0x67, 0, 0, 1, 0x68, 0, 0, 1, 0x41})
	f.Fuzz(func(t *testing.T, b []byte) {
		err := Check(b)
		if err == nil && (len(b) == 0 || !bytes.HasPrefix(b, []byte{0, 0, 1}) && !bytes.HasPrefix(b, []byte{0, 0, 0, 1})) {
			t.Fatal("accepted an access unit without a leading start code")
		}
		_ = HasIDR(b)
	})
}
