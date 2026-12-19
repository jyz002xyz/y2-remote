package keylayout

import (
	"errors"
	"testing"
)

func reader(m map[string]string) Reader {
	return func(k string) (string, error) {
		v, ok := m[k]
		if !ok {
			return "", errors.New("no such key")
		}
		return v, nil
	}
}

func TestDetect(t *testing.T) {
	cases := []struct {
		name       string
		mru, srcs  string
		want, from string
		wantErr    bool
	}{
		{"xkb jp", "[('xkb', 'jp')]", "[('xkb', 'jp')]", "jp", "mru-sources xkb:jp", false},
		{"ibus engine falls back to the xkb source", "[('ibus', 'anthy'), ('xkb', 'jp')]", "[('ibus', 'anthy'), ('xkb', 'jp')]",
			"jp", "mru-sources ibus:anthy -> sources xkb:jp", false},
		{"ibus xkb engine", "[('ibus', 'xkb:jp::jpn')]", "[('xkb', 'us')]", "jp", "mru-sources ibus:xkb:jp::jpn", false},
		{"ibus xkb engine with variant", "[('ibus', 'xkb:us:dvorak:eng')]", "[]", "us+dvorak", "mru-sources ibus:xkb:us:dvorak:eng", false},
		{"empty mru uses sources", "@a(ss) []", "[('xkb', 'us')]", "us", "sources xkb:us", false},
		{"jp variant", "[('xkb', 'jp+OADG109A')]", "", "jp", "mru-sources xkb:jp+OADG109A", false},
		{"unsupported", "[('xkb', 'gb')]", "", "gb", "mru-sources xkb:gb", false},
		{"kana variant is not jp", "[('xkb', 'jp+kana')]", "", "jp+kana", "mru-sources xkb:jp+kana", false},
		{"no sources", "@a(ss) []", "@a(ss) []", "", "", true},
		{"ibus without xkb", "[('ibus', 'mozc-jp')]", "[('ibus', 'mozc-jp')]", "", "mru-sources ibus:mozc-jp", true},
	}
	for _, c := range cases {
		m := map[string]string{"mru-sources": c.mru}
		if c.srcs != "" {
			m["sources"] = c.srcs
		}
		got, from, err := Detect(reader(m))
		if got != c.want || from != c.from || (err != nil) != c.wantErr {
			t.Errorf("%s: got %q %q %v; want %q %q err=%v", c.name, got, from, err, c.want, c.from, c.wantErr)
		}
	}
	if _, _, err := Detect(reader(nil)); err == nil {
		t.Error("no error when gsettings cannot be read")
	}
}
