package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/diag"
)

func postDiag(h http.Handler, body, origin string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/diag", strings.NewReader(body))
	req.Host = "localhost:8443"
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	addSession(req, c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// POST /api/diag needs a login and the exact Origin, keeps the cleaned events next to the audit log (0600) and never
// the typed text; /api/session carries the web version.
func TestDiagAPI(t *testing.T) {
	s := newTestServer(t, base())
	if s.diag == nil { // the test servers share an in-memory audit log without a path
		s.diag = diag.NewStore(t.TempDir())
	}
	h := s.Handler()
	const origin = "http://localhost:8443"
	body := `{"page":{"web":"0badf00d","platform":"linux-wayland","layout":"jp"},"events":[
	  {"at":1,"type":"keydown","code":"Digit2","key":"@","target":"sink","result":"keydown Digit2"},
	  {"at":2,"type":"beforeinput","input_type":"insertText","data_len":1,"data":"@zq7","target":"sink","result":"beforeinput insertText"},
	  {"at":3,"type":"keydown","code":"KeyX","key":"x","target":"keyfield","result":"keydown KeyX"}]}`

	if rec := postDiag(h, body, origin, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("not logged in: %d", rec.Code)
	}
	user := login(t, s)
	if rec := postDiag(h, body, "http://localhost:9999", user); rec.Code != http.StatusForbidden {
		t.Fatalf("different Origin: %d", rec.Code)
	}
	if rec := postDiag(h, "[1,2]", origin, user); rec.Code != http.StatusBadRequest {
		t.Fatalf("not diagnostics: %d", rec.Code)
	}
	rec := postDiag(h, body, origin, user)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"events":3`) {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	b, err := os.ReadFile(s.diag.Path())
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, want := range []string{`"code":"digit"`, `"input_type":"insertText"`, `"data_len":1`, `"server_web":"` + s.webVersion() + `"`, `"web":"0badf00d"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("%s is missing: %s", want, got)
		}
	}
	for _, never := range []string{"@", "zq7", "KeyX"} {
		if strings.Contains(got, never) {
			t.Fatalf("%q was kept: %s", never, got)
		}
	}
	if runtime.GOOS != "windows" { // on Windows the DACL is checked in internal/diag
		if fi, err := os.Stat(s.diag.Path()); err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode: %v %v", fi, err)
		}
	}
	// the person's own note: one line, and only what is in its field
	if rec := postDiag(h, `{"note":"  右クリックが\n二回 出た\u0000  "}`, origin, user); rec.Code != http.StatusOK {
		t.Fatalf("note: %d %s", rec.Code, rec.Body)
	}
	if b, err := os.ReadFile(s.diag.Path()); err != nil || !strings.Contains(string(b), `"note":"右クリックが 二回 出た"`) || strings.Count(string(b), `"note"`) != 1 {
		t.Fatalf("note: %v %s", err, b)
	}
	if v, _ := s.sessionExtra(false)["web_version"].(string); v != s.webVersion() || len(v) != 8 {
		t.Fatalf("web_version in /api/session: %q", v)
	}
}
