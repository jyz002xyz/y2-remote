package server

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// The web version follows the content of the served files: the same content gives the same fingerprint, a change in
// any served file (or a file going missing) gives another one, and files that are not served do not count.
func TestWebVersion(t *testing.T) {
	dir := t.TempDir()
	for _, n := range webFiles() {
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("// "+n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{cfg: Config{WebDir: dir}}
	v1 := s.webVersion()
	if !regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(v1) {
		t.Fatalf("not 8 hexadecimal digits: %q", v1)
	}
	if v := s.webVersion(); v != v1 {
		t.Fatalf("the same files gave %s, then %s", v1, v)
	}
	// Another gateway over a copy with the same content: the same fingerprint (only the content counts)
	if v := (&Server{cfg: Config{WebDir: dir}}).webVersion(); v != v1 {
		t.Fatalf("a second gateway over the same files gave %s, not %s", v, v1)
	}

	// A file that is not served does not count
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if v := s.webVersion(); v != v1 {
		t.Fatalf("a file that is not served changed the fingerprint: %s -> %s", v1, v)
	}

	// A served file changed (with a newer time, as an update does): another fingerprint
	app := filepath.Join(dir, "app.js")
	if err := os.WriteFile(app, []byte("// app.js, newer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(app, later, later); err != nil {
		t.Fatal(err)
	}
	v2 := s.webVersion()
	if v2 == v1 {
		t.Fatalf("changing app.js kept the fingerprint %s", v1)
	}

	// A served file missing: another fingerprint again
	if err := os.Remove(filepath.Join(dir, "layout.js")); err != nil {
		t.Fatal(err)
	}
	if v := s.webVersion(); v == v2 || v == v1 {
		t.Fatalf("a missing layout.js kept the fingerprint %s", v)
	}
}
