package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/conv"
)

func postConv(h http.Handler, body, origin string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/conv", strings.NewReader(body))
	req.Host = "localhost:8443"
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	addSession(req, c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func writeConvDict(t *testing.T, dir string) string {
	t.Helper()
	n := 2
	w := &conv.Writer{N: n, Unknown: 1, Conn: make([]int16, n*n)}
	for _, x := range [][2]string{{"にほんご", "日本語"}, {"にほん", "日本"}, {"ご", "語"}} {
		if err := w.Add(x[0], 1, 1, 1000, x[1]); err != nil {
			t.Fatal(err)
		}
	}
	data, err := w.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, conv.FileName(data))
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// POST /api/conv needs a login and the exact Origin, takes a reading of printable characters (at most 64), answers
// "loading" while the dictionary is read, then the candidates; the reading is never logged; the dictionary file is
// not served to pages; a session asking too often is refused for a while.
func TestConvAPI(t *testing.T) {
	s := newTestServer(t, base())
	var logs bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h := s.Handler()
	const origin = "http://localhost:8443"
	const body = `{"r":"にほんご"}`
	user := login(t, s)

	if rec := postConv(h, body, origin, user); rec.Code != http.StatusConflict {
		t.Fatalf("no dictionary: %d %s", rec.Code, rec.Body)
	}
	if s.convAvailable() {
		t.Fatal("conversion offered without a dictionary")
	}
	dir := filepath.Join(s.cfg.WebDir, dictDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := writeConvDict(t, dir)
	if !s.convAvailable() {
		t.Fatal("conversion not offered with a dictionary")
	}

	if rec := postConv(h, body, origin, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("not logged in: %d", rec.Code)
	}
	if rec := postConv(h, body, "http://localhost:9999", user); rec.Code != http.StatusForbidden {
		t.Fatalf("different Origin: %d", rec.Code)
	}
	for _, bad := range []string{`{"r":""}`, `{"r":"` + strings.Repeat("あ", conv.MaxReading+1) + `"}`, `{"r":"に\u0007"}`, `{"r":"に ほ"}`, `[1]`,
		`{"r":"にほんご","s":-1}`, `{"r":"にほんご","s":5}`, `{"r":"にほんご","s":"2"}`} {
		if rec := postConv(h, bad, origin, user); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	var got struct {
		OK bool             `json:"ok"`
		C  []conv.Candidate `json:"c"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := postConv(h, body, origin, user)
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control %q", rec.Header().Get("Cache-Control"))
			}
			break
		}
		if rec.Code != http.StatusServiceUnavailable || time.Now().After(deadline) {
			t.Fatalf("conversion: %d %s", rec.Code, rec.Body)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !got.OK || len(got.C) == 0 || got.C[0].Text != "日本語" || got.C[0].N != 4 {
		t.Fatalf("candidates %+v", got)
	}
	// the first phrase: its end in the answer, and candidates for it only when the request gives its end
	for body, want := range map[string]string{body: "日本語 4 4", `{"r":"にほんご","s":3}`: "日本 3 3"} {
		rec := postConv(h, body, origin, user)
		var a struct {
			C []conv.Candidate `json:"c"`
			S int              `json:"s"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || len(a.C) == 0 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		if g := fmt.Sprintf("%s %d %d", a.C[0].Text, a.C[0].N, a.S); g != want {
			t.Fatalf("%s: %s, want %s", body, g, want)
		}
	}
	// the dictionary is not a web file
	if rec := getDict(h, "/dict/"+filepath.Base(p), user); rec.Code == http.StatusOK {
		t.Fatal("the conversion dictionary was served")
	}
	// too often: refused, and allowed again after a while
	refused := false
	for i := 0; i < convBurst+5; i++ {
		if rec := postConv(h, body, origin, user); rec.Code == http.StatusTooManyRequests {
			refused = true
			break
		}
	}
	if !refused {
		t.Fatal("never refused")
	}
	if !s.convAllow("another session", time.Now()) {
		t.Fatal("another session was refused")
	}
	for _, secret := range []string{"にほんご", "日本語", "にほ"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("%q reached the log: %s", secret, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "Japanese conversion dictionary loaded") {
		t.Fatalf("no load record: %s", logs.String())
	}
}
