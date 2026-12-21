package keychars

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLookupLettersAndDigits(t *testing.T) {
	for _, layout := range Layouts() {
		cases := map[rune]Key{
			'a': {Code: "KeyA"}, 'z': {Code: "KeyZ"}, 'A': {Code: "KeyA", Shift: true}, 'Q': {Code: "KeyQ", Shift: true},
			'0': {Code: "Digit0"}, '7': {Code: "Digit7"},
		}
		for r, want := range cases {
			got, ok := Lookup(layout, r)
			if !ok || got != want {
				t.Errorf("%s %q: got %+v %v, want %+v", layout, r, got, ok, want)
			}
		}
	}
}

func TestLookupSymbols(t *testing.T) {
	cases := []struct {
		layout string
		r      rune
		want   Key
	}{
		{"jp", '@', Key{"BracketLeft", false}},
		{"jp", '"', Key{"Digit2", true}},
		{"jp", ':', Key{"Quote", false}},
		{"jp", '*', Key{"Quote", true}},
		{"jp", '=', Key{"Minus", true}},
		{"jp", '~', Key{"Equal", true}},
		{"jp", '\\', Key{"IntlRo", false}},
		{"jp", '_', Key{"IntlRo", true}},
		{"jp", '|', Key{"IntlYen", true}},
		{"jp", ']', Key{"Backslash", false}},
		{"jp", ' ', Key{"Space", false}},
		{"us", '@', Key{"Digit2", true}},
		{"us", '"', Key{"Quote", true}},
		{"us", ')', Key{"Digit0", true}},
		{"us", '\\', Key{"Backslash", false}},
		{"us", '~', Key{"Backquote", true}},
		{"us", '_', Key{"Minus", true}},
	}
	for _, c := range cases {
		got, ok := Lookup(c.layout, c.r)
		if !ok || got != c.want {
			t.Errorf("%s %q: got %+v %v, want %+v", c.layout, c.r, got, ok, c.want)
		}
	}
}

func TestEveryPrintableASCII(t *testing.T) {
	for _, layout := range Layouts() {
		for r := rune(0x20); r < 0x7f; r++ {
			if _, ok := Lookup(layout, r); !ok {
				t.Errorf("%s: %q cannot be typed", layout, r)
			}
		}
	}
}

func TestLookupRejects(t *testing.T) {
	// Kana, kanji, fullwidth forms, control characters, non-ASCII letters and an unknown layout
	for _, r := range []rune{'\u3042', '\u30a2', '\u6f22', '\uff41', '\uff01', '\u00e9', '\u00a5', '\t', '\n', 0, 0x7f, '\u20ac'} {
		for _, layout := range Layouts() {
			if k, ok := Lookup(layout, r); ok {
				t.Errorf("%s %q: unexpectedly typed as %+v", layout, r, k)
			}
		}
	}
	if _, ok := Lookup("de", 'a'); ok {
		t.Error("unknown layout accepted")
	}
	if _, ok := Lookup("", 'a'); ok {
		t.Error("empty layout accepted")
	}
}

func TestLayouts(t *testing.T) {
	if got := strings.Join(Layouts(), ","); got != "jp,us" {
		t.Errorf("Layouts() = %s", got)
	}
}

func TestParseRejects(t *testing.T) {
	bad := []string{
		`{"layouts":{}}`,
		`{"layouts":{"jp":{"ab":{"code":"KeyA","shift":false}}}}`,
		`{"layouts":{"jp":{"a":{"code":"KeyA","shift":false}}}}`,
		`{"layouts":{"jp":{"!":{"code":"Digit 1","shift":true}}}}`,
		`{"layouts":{"jp":{"!":{"code":"Digit1","shift":true,"x":1}}}}`,
		`{"layouts":{"JP":{"!":{"code":"Digit1","shift":true}}}}`,
		`{"other":1}`,
	}
	for _, b := range bad {
		if _, err := parse([]byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}

// The JSON decoder keeps the last of duplicate keys silently: make sure the file has none.
func TestNoDuplicateEntries(t *testing.T) {
	n := 0
	for _, m := range parsed.Layouts {
		n += len(m)
	}
	if c := bytes.Count(tableJSON, []byte(`"code"`)); c != n {
		t.Errorf("keychars.json has %d entries but %d distinct characters (duplicates?)", c, n)
	}
}

func TestChars(t *testing.T) {
	for _, l := range Layouts() {
		cs := Chars(l)
		if len(cs) == 0 {
			t.Fatalf("%s: no characters", l)
		}
		for i, r := range cs {
			if i > 0 && cs[i-1] >= r {
				t.Fatalf("%s: not sorted at %q", l, r)
			}
			if _, ok := Lookup(l, r); !ok || isLetterOrDigit(r) {
				t.Fatalf("%s: %q is not a listed symbol", l, r)
			}
		}
	}
	if Chars("xx") != nil {
		t.Fatal("an unknown layout must return nil")
	}
}

// web/keychars.js must be exactly what the generator writes (run `go run ./keychars/gen` in ipc/ after changing the
// table).
func TestGeneratedJSUpToDate(t *testing.T) {
	path := filepath.Join("..", "..", "web", "keychars.js")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v (run `go run ./keychars/gen` in ipc/)", path, err)
	}
	// A Windows checkout may turn the line endings into CRLF (core.autocrlf); compare with LF line endings
	got = bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(got, GenerateJS()) {
		t.Fatalf("%s is out of date: run `go run ./keychars/gen` in ipc/", path)
	}
}
