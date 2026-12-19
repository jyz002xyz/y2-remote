package scancode

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Every key helper-linux can inject must have a scan code, except keys that have no PC/AT set 1 code at all.
var noScanCode = map[string]bool{
	"Lang3": true, "Lang4": true, "Lang5": true, "NumpadParenLeft": true, "NumpadParenRight": true,
	"Help": true, "Again": true, "Undo": true, "Copy": true, "Paste": true, "Cut": true, "Find": true,
	"Open": true, "Props": true, "Eject": true,
}

func TestSameKeysAsLinux(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "..", "helper-linux", "internal", "keymap", "keymap.go"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`"([A-Za-z0-9]+)":\s*\d+`)
	linux := map[string]bool{}
	for _, m := range re.FindAllStringSubmatch(string(src), -1) {
		linux[m[1]] = true
	}
	if len(linux) < 100 {
		t.Fatalf("read only %d keys from keymap.go", len(linux))
	}
	for code := range linux {
		_, ok := Lookup(code)
		if ok == noScanCode[code] {
			t.Errorf("%s: in the table = %v, listed as having no scan code = %v", code, ok, noScanCode[code])
		}
	}
	for code := range table {
		if !linux[code] {
			t.Errorf("%s is not in helper-linux's table", code)
		}
	}
}

func TestScanCodesAreUnique(t *testing.T) {
	seen := map[Key]string{}
	for code, k := range table {
		if k.Code == 0 || k.Code > 0x7F {
			t.Errorf("%s: scan code %#x out of range", code, k.Code)
		}
		if prev, dup := seen[k]; dup {
			t.Errorf("%s and %s share %+v", code, prev, k)
		}
		seen[k] = code
	}
}

func TestKnownKeys(t *testing.T) {
	cases := map[string]Key{
		"KeyA": {0x1E, false}, "Enter": {0x1C, false}, "NumpadEnter": {0x1C, true},
		"ControlRight": {0x1D, true}, "ArrowLeft": {0x4B, true}, "Numpad4": {0x4B, false},
		"IntlYen": {0x7D, false}, "IntlRo": {0x73, false}, "Backquote": {0x29, false},
		"NumLock": {0x45, true}, "Pause": {0x45, false},
	}
	for code, want := range cases {
		if got, ok := Lookup(code); !ok || got != want {
			t.Errorf("%s: got %+v (%v), want %+v", code, got, ok, want)
		}
	}
	if _, ok := Lookup("NoSuchKey"); ok {
		t.Error("unknown code found")
	}
}
