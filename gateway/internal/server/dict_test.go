package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func getDict(h http.Handler, path string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Host = "localhost:8443"
	if c != nil {
		req.AddCookie(c) // like the browser fetching a file: the cookie only
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func writeDict(t *testing.T, dir, lang, content string) string {
	t.Helper()
	sum := sha256.Sum256([]byte(content))
	name := lang + "." + hex.EncodeToString(sum[:8]) + ".txt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return name
}

// Dictionaries are served from web/dict by the shape of their names: only for a session, only when the content
// matches the name, cached for long (the other files stay no-store); /api/session offers the newest one per language.
func TestDictionaries(t *testing.T) {
	s := newTestServer(t, base())
	dir := filepath.Join(s.cfg.WebDir, dictDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := s.dictionaries(); len(got) != 0 {
		t.Fatalf("no dictionaries yet: %v", got)
	}
	old := writeDict(t, dir, "en", "the\t110\n")
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, old), past, past); err != nil {
		t.Fatal(err)
	}
	cur := writeDict(t, dir, "en", "the\t110\nhouse\t86\n")
	// a file whose content is not what its name says, and names of other shapes
	bad := "en.0123456789abcdef.txt"
	if err := os.WriteFile(filepath.Join(dir, bad), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "en.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, cur), filepath.Join(dir, "ja.0000000000000000.txt")); err != nil {
		t.Logf("no symbolic link (%v); the link case is not checked", err) // Windows without the privilege
	}

	got := s.dictionaries()
	if len(got) != 1 || got["en"] != "/dict/"+cur {
		t.Fatalf("offered %v, want en=/dict/%s", got, cur)
	}

	h := s.Handler()
	if rec := getDict(h, "/dict/"+cur, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("not logged in: %d", rec.Code)
	}
	user := login(t, s)
	rec := getDict(h, "/dict/"+cur, user)
	if rec.Code != http.StatusOK || rec.Body.String() != "the\t110\nhouse\t86\n" {
		t.Fatalf("dictionary: %d %q", rec.Code, rec.Body)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "private, max-age=31536000, immutable" {
		t.Fatalf("Cache-Control %q", cc)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type %q", ct)
	}
	for _, p := range []string{"/dict/" + bad, "/dict/en.txt", "/dict/ja.0000000000000000.txt", "/dict/..%2fapp.js", "/dict/EN." + cur[3:]} {
		if rec := getDict(h, p, user); rec.Code != http.StatusNotFound {
			t.Fatalf("%s: %d, want 404", p, rec.Code)
		}
	}
	// the other files keep no-store
	if rec := getDict(h, "/app.js", user); rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("app.js: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	// a dictionary changed after it was offered is no longer served under its name
	if err := os.WriteFile(filepath.Join(dir, cur), []byte("tampered\t1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := getDict(h, "/dict/"+cur, user); rec.Code != http.StatusNotFound {
		t.Fatalf("changed dictionary: %d", rec.Code)
	}
	if got := s.dictionaries(); got["en"] != "/dict/"+old {
		t.Fatalf("after the change, offered %v (want the older, still matching one)", got)
	}
}
