package server

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/prefs"
)

func prefsRequest(h http.Handler, method, body, origin string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/prefs", strings.NewReader(body))
	req.Host = "localhost:8443"
	if method == "POST" {
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
	}
	addSession(req, c)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getPrefs(t *testing.T, h http.Handler, c *http.Cookie) map[string]prefs.Prefs {
	t.Helper()
	rec := prefsRequest(h, "GET", "", "", c)
	var res struct{ Prefs map[string]prefs.Prefs }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Prefs == nil {
		t.Fatalf("GET: %d %s", rec.Code, rec.Body)
	}
	return res.Prefs
}

// A gateway as it is started opens the settings and forgets those of a passkey that is deleted
func TestNewForgetsPrefsOfDeletedPasskeys(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the admin socket is a named pipe there")
	}
	dir, err := os.MkdirTemp("", "y2") // a short path, for the sockets
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cfg := Config{Listen: "127.0.0.1:18943", ICEPort: 18944, RPID: "localhost", CredDir: filepath.Join(dir, "cred"),
		AuditPath: filepath.Join(dir, "state", "audit.log"), Socket: filepath.Join(dir, "h.sock"),
		AdminSocket: filepath.Join(dir, "a.sock"), WebDir: "../../../web"}
	s, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer s.audit.Close()
	defer s.engine.Load().Close()
	defer s.admin.Close()
	if s.prefs == nil || s.auth.OnDelete == nil {
		t.Fatal("the gesture settings are not connected")
	}
	id := auth.EncodeID([]byte("cred"))
	if _, _, err := s.prefs.Save(id, "linux", prefs.Prefs{"tap3": "none"}); err != nil {
		t.Fatal(err)
	}
	s.auth.OnDelete([]byte("cred"))
	if got := s.prefs.Get(id); len(got) != 0 {
		t.Fatalf("kept: %v", got)
	}
}

// The settings belong to the passkey of the session: another passkey neither sees nor changes them, whatever a request
// says. They need a login and the exact Origin, and the audit log has the names of the settings, not the values.
func TestPrefsAPI(t *testing.T) {
	s := newTestServer(t, base())
	dir := t.TempDir()
	var err error
	if s.audit, err = audit.Open(filepath.Join(dir, "audit.log")); err != nil {
		t.Fatal(err)
	}
	defer s.audit.Close()
	h := s.Handler()
	const origin = "http://localhost:8443"
	const body = `{"platform":"linux","prefs":{"tap3":"zoom_reset","bogus":"1","swipe_up":"evil"},"credential":"b3RoZXI","id":"b3RoZXI"}`
	for _, id := range []string{"cred", "other"} {
		if err := s.auth.Store.Add(auth.Record{Credential: webauthn.Credential{ID: []byte(id)}, Label: id}); err != nil {
			t.Fatal(err)
		}
	}
	user, other := login(t, s), loginAs(t, s, "other", true)
	if rec := prefsRequest(h, "GET", "", "", user); rec.Code != http.StatusConflict {
		t.Fatalf("not kept, GET: %d", rec.Code)
	}
	if rec := prefsRequest(h, "POST", body, origin, user); rec.Code != http.StatusConflict {
		t.Fatalf("not kept, POST: %d", rec.Code)
	}
	if s.prefs, err = prefs.Open(filepath.Join(dir, "prefs"), "localhost", credentialIDs(s.auth.Store), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}

	for _, m := range []string{"GET", "POST"} {
		if rec := prefsRequest(h, m, body, origin, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s, not logged in: %d", m, rec.Code)
		}
	}
	if rec := prefsRequest(h, "POST", body, "http://localhost:9999", user); rec.Code != http.StatusForbidden {
		t.Fatalf("different Origin: %d", rec.Code)
	}
	for _, bad := range []string{"[1]", `{"platform":"linux"}`, `{"platform":"beos","prefs":{}}`, `{"platform":"linux","prefs":{"tap3":3}}`} {
		if rec := prefsRequest(h, "POST", bad, origin, user); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	rec := prefsRequest(h, "POST", body, origin, user)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"prefs":{"tap3":"zoom_reset"}`) {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	want := map[string]prefs.Prefs{"linux": {"tap3": "zoom_reset"}}
	if got := getPrefs(t, h, user); !reflect.DeepEqual(got, want) {
		t.Fatalf("kept: %v", got)
	}
	if got := getPrefs(t, h, other); len(got) != 0 {
		t.Fatalf("another passkey sees %v", got)
	}
	if rec := prefsRequest(h, "POST", `{"platform":"linux","prefs":{}}`, origin, other); rec.Code != http.StatusOK {
		t.Fatalf("another passkey: %d", rec.Code)
	}
	if got := getPrefs(t, h, user); !reflect.DeepEqual(got, want) {
		t.Fatalf("changed by another passkey: %v", got)
	}
	b, err := os.ReadFile(filepath.Join(dir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); strings.Count(got, `"prefs_changed"`) != 1 || !strings.Contains(got, `"changed":["tap3"]`) || strings.Contains(got, "zoom_reset") {
		t.Fatalf("audit log: %s", got)
	}

	// A save that comes while the passkey is being deleted leaves nothing behind
	if _, err := s.auth.Store.Delete([]byte("cred")); err != nil {
		t.Fatal(err)
	}
	if rec := prefsRequest(h, "POST", `{"platform":"linux","prefs":{"tap3":"none"}}`, origin, user); rec.Code != http.StatusUnauthorized {
		t.Fatalf("deleted passkey: %d", rec.Code)
	}
	if got := s.prefs.Get(auth.EncodeID([]byte("cred"))); len(got) != 0 {
		t.Fatalf("kept for a deleted passkey: %v", got)
	}
}
