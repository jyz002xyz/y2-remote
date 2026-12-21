//go:build windows

package keylayout

import (
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procLoadKeyboardLayoutW = user32.NewProc("LoadKeyboardLayoutW")

// The US layout, checked through the real Windows functions, types the keys of the "us" table (and a layout that types
// differently is not named): runs on the CI's Windows runner.
func TestTypedOnRealLayouts(t *testing.T) {
	load := func(klid string) uintptr {
		p, err := windows.UTF16PtrFromString(klid)
		if err != nil {
			t.Fatal(err)
		}
		// KLF_NOTELLSHELL: load for this process only (the user's active layout is unchanged)
		h, _, err := procLoadKeyboardLayoutW.Call(uintptr(unsafe.Pointer(p)), 0x80)
		if h == 0 {
			t.Skipf("cannot load layout %s: %v", klid, err)
		}
		return h
	}
	if got := MatchKeys(typedOn(load("00000409"))); got != "us" {
		t.Errorf("US layout: MatchKeys = %q, want us", got)
	}
	// United Kingdom: Shift+2 types ", so it is neither us nor jp
	if got := MatchKeys(typedOn(load("00000809"))); got != "" {
		t.Errorf("UK layout: MatchKeys = %q, want \"\"", got)
	}
	// Japanese: depends on the machine's keyboard type (jp on a 106/109-key keyboard, us on the 101-key layer), so
	// only logged
	h := load("00000411")
	t.Logf("Japanese layout: HKL %08x, MatchKeys = %q", uint32(h), MatchKeys(typedOn(h)))
}
