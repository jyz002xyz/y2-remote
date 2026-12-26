package prefs

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

var discard = slog.New(slog.DiscardHandler)

func open(t *testing.T, dir string, known ...string) *Store {
	t.Helper()
	s, err := Open(dir, "example.test", known, discard)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestClean(t *testing.T) {
	got := Clean(Prefs{"tap3": "none", "swipe_up": "overview", "long_press": "keyboard", "scroll_wide": "7", "unknown": "none", "swipe_left": "<b>"})
	if want := (Prefs{"tap3": "none"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k, c := range Choices {
		if len(Clean(Prefs{k: c.Default})) != 0 {
			t.Errorf("%s: the default was kept", k)
		}
		n := 0
		for _, v := range c.Values {
			n += len(Clean(Prefs{k: v}))
		}
		if n != len(c.Values)-1 {
			t.Errorf("%s: %d of %d values are kept; the default must be one of them", k, n, len(c.Values))
		}
	}
}

func TestSaveAndOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prefs")
	s := open(t, dir, "a", "b")
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file was written without a save")
	}
	kept, changed, err := s.Save("a", "linux", Prefs{"tap3": "none", "pointer_wide": "2", "x": "y"})
	if err != nil || !reflect.DeepEqual(kept, Prefs{"tap3": "none", "pointer_wide": "2"}) || !reflect.DeepEqual(changed, []string{"pointer_wide", "tap3"}) {
		t.Fatalf("%v %v %v", kept, changed, err)
	}
	if _, changed, err := s.Save("a", "linux", kept); err != nil || changed != nil {
		t.Fatalf("the same again: %v %v", changed, err)
	}
	if _, _, err := s.Save("a", "macos", Prefs{"swipe_up": "none"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Save("b", "linux", Prefs{"tap3": "keyboard"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Save("a", "beos", Prefs{}); !errors.Is(err, ErrPlatform) {
		t.Fatalf("unknown platform: %v", err)
	}
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(s.path); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("file: %v %v", fi, err)
		}
		if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("directory: %v %v", fi, err)
		}
	}

	// Opened again, b's passkey is gone
	s = open(t, dir, "a")
	want := map[string]Prefs{"linux": {"tap3": "none", "pointer_wide": "2"}, "macos": {"swipe_up": "none"}}
	if got := s.Get("a"); !reflect.DeepEqual(got, want) {
		t.Fatalf("a: %v", got)
	}
	if got := s.Get("b"); len(got) != 0 {
		t.Fatalf("b: %v", got)
	}
	s.Get("a")["linux"]["tap3"] = "hud"
	if got := s.Get("a"); !reflect.DeepEqual(got, want) {
		t.Fatal("Get does not return a copy")
	}
	// Back to the defaults, then forgotten: nothing is left in the file
	if _, _, err := s.Save("a", "macos", Prefs{}); err != nil {
		t.Fatal(err)
	}
	if got := s.Get("a"); len(got) != 1 {
		t.Fatalf("after the defaults: %v", got)
	}
	if err := s.Forget("a"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(s.path)
	if err != nil || strings.Contains(string(b), "tap3") || len(s.Get("a")) != 0 {
		t.Fatalf("after Forget: %s %v", b, err)
	}
}

// A save that cannot be written is an error, and what was kept before stays
func TestSaveCannotWrite(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, "a")
	if _, _, err := s.Save("a", "linux", Prefs{"tap3": "none"}); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(s.path, "x.json") // below a file
	if _, _, err := s.Save("a", "linux", Prefs{"tap3": "hud"}); err == nil {
		t.Fatal("no error")
	}
	if got := s.Get("a"); !reflect.DeepEqual(got, map[string]Prefs{"linux": {"tap3": "none"}}) {
		t.Fatalf("kept: %v", got)
	}
}

func TestSaveTooOften(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "prefs"))
	n := 0
	for ; n < 100; n++ {
		if _, _, err := s.Save("a", "linux", Prefs{}); err != nil {
			if !errors.Is(err, ErrBusy) {
				t.Fatal(err)
			}
			break
		}
	}
	if n < saveBurst || n > saveBurst+5 {
		t.Fatalf("%d saves in a row", n)
	}
	if _, _, err := s.Save("b", "linux", Prefs{}); err != nil {
		t.Fatalf("another passkey: %v", err)
	}
}

func TestDamagedFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "prefs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "example.test.json")
	for _, content := range []string{"", "{", `{"version":2,"passkeys":{"a":{"linux":{"tap3":"none"}}}}`, strings.Repeat(" ", maxBytes) + `{"version":1}`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		s := open(t, dir, "a")
		if len(s.Get("a")) != 0 {
			t.Fatalf("%.20q: %v", content, s.Get("a"))
		}
		if _, _, err := s.Save("a", "linux", Prefs{"tap3": "none"}); err != nil {
			t.Fatalf("%.20q: %v", content, err)
		}
	}
	// Values that were edited by hand are checked too
	if err := os.WriteFile(path, []byte(`{"version":1,"passkeys":{"a":{"linux":{"tap3":"rm -rf","swipe_up":"none"},"beos":{"tap3":"none"}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := open(t, dir, "a").Get("a"); !reflect.DeepEqual(got, map[string]Prefs{"linux": {"swipe_up": "none"}}) {
		t.Fatalf("edited: %v", got)
	}
}

func TestRefusesLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege")
	}
	dir := filepath.Join(t.TempDir(), "prefs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "other.json")
	if err := os.WriteFile(target, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "example.test.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "example.test", nil, discard); err == nil {
		t.Fatal("a link was followed")
	}
}

// The page has the same table (web/touch.js), written as JSON between two markers.
func TestChoicesMatchTheClient(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "web", "touch.js"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)// GESTURE_CHOICES begin.*?const GESTURE_CHOICES = (\{.*?\});\s*// GESTURE_CHOICES end`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no table in web/touch.js")
	}
	var web map[string][]string // the default, then the other values
	if err := json.Unmarshal(m[1], &web); err != nil {
		t.Fatal(err)
	}
	if len(web) != len(Choices) {
		t.Errorf("%d settings in the page, %d here", len(web), len(Choices))
	}
	for k, c := range Choices {
		w := web[k]
		if len(w) == 0 || w[0] != c.Default {
			t.Errorf("%s: %v in the page, default %s here", k, w, c.Default)
			continue
		}
		have := map[string]bool{}
		for _, v := range w {
			have[v] = true
		}
		if len(w) != len(c.Values) || len(have) != len(w) {
			t.Errorf("%s: %v in the page, %v here", k, w, c.Values)
		}
		for _, v := range c.Values {
			if !have[v] {
				t.Errorf("%s: %s is not in the page", k, v)
			}
		}
	}
}
