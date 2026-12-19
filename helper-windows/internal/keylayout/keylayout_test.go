package keylayout

import "testing"

func TestFromHKL(t *testing.T) {
	for _, tc := range []struct {
		hkl    uint32
		kbType int
		want   string
	}{
		{0x04110411, 7, "jp"},
		{0x04110411, 4, "klid-04110411"}, // Japanese language on a 101/102-key keyboard
		{0x04090409, 4, "us"},
		{0x00000409, 4, "us"},
		{0xf0020409, 4, "klid-f0020409"}, // US Dvorak
		{0x08090809, 4, "klid-08090809"}, // United Kingdom
	} {
		if got := FromHKL(tc.hkl, tc.kbType); got != tc.want {
			t.Errorf("FromHKL(%08x, %d) = %q, want %q", tc.hkl, tc.kbType, got, tc.want)
		}
	}
}
