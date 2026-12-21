package keylayout

import (
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

// tableTyped is a fake layout that types what the shared table says for layout, with the changes in diff (key ->
// text; "" for a key that types nothing).
func tableTyped(layout string, diff map[keychars.Key]string) Typed {
	byKey := map[keychars.Key]string{}
	add := func(r rune) {
		if k, ok := keychars.Lookup(layout, r); ok {
			byKey[k] = string(r)
		}
	}
	for r := rune(0x20); r < 0x7f; r++ {
		add(r)
	}
	for k, v := range diff {
		byKey[k] = v
	}
	return func(k keychars.Key) (string, bool) {
		s, ok := byKey[k]
		return s, ok && s != ""
	}
}

func TestMatchKeys(t *testing.T) {
	for _, tc := range []struct {
		name  string
		typed Typed
		want  string
	}{
		{"US", tableTyped("us", nil), "us"},
		{"Japanese", tableTyped("jp", nil), "jp"},
		// One key differs (the AZERTY-like A/Q swap): not named
		{"one letter differs", tableTyped("us", map[keychars.Key]string{{Code: "KeyQ"}: "a", {Code: "KeyA"}: "q"}), ""},
		// One symbol differs (Shift+2 types " as on a UK layout): not named
		{"one symbol differs", tableTyped("us", map[keychars.Key]string{{Code: "Digit2", Shift: true}: `"`}), ""},
		// A key that types nothing (a dead key)
		{"dead key", tableTyped("us", map[keychars.Key]string{{Code: "Backquote"}: ""}), ""},
		{"nothing typed", func(keychars.Key) (string, bool) { return "", false }, ""},
	} {
		if got := MatchKeys(tc.typed); got != tc.want {
			t.Errorf("%s: MatchKeys = %q, want %q", tc.name, got, tc.want)
		}
	}
}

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
