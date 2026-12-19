package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
)

type fakeHooks struct {
	deadline          time.Time
	trial             bool
	confirmed, revert []string
}

func (f *fakeHooks) TrialDeadline() (time.Time, bool) { return f.deadline, f.trial }
func (f *fakeHooks) Confirm(by string) error {
	if !f.trial {
		return errors.New("no change is awaiting confirmation")
	}
	f.confirmed = append(f.confirmed, by)
	f.trial = false
	return nil
}
func (f *fakeHooks) RevertAndRestart(by string) error {
	if !f.trial {
		return errors.New("no change is awaiting confirmation")
	}
	f.revert = append(f.revert, by)
	f.trial = false
	return nil
}

func postSettings(h http.Handler, action, origin string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/settings/"+action, strings.NewReader("{}"))
	req.Host = "localhost:8443"
	req.Header.Set("Origin", origin)
	req.Header.Set("Content-Type", "application/json")
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSettingsAPI(t *testing.T) {
	hooks := &fakeHooks{trial: true, deadline: time.Now().Add(time.Minute)}
	cfg := base()
	cfg.Settings = hooks
	s := newTestServer(t, cfg)
	h := s.Handler()
	const origin = "http://localhost:8443"

	if rec := postSettings(h, "confirm", origin, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("not logged in: %d", rec.Code)
	}
	user := login(t, s)
	if rec := postSettings(h, "confirm", origin, user); rec.Code != http.StatusForbidden {
		t.Fatalf("not an admin: %d", rec.Code)
	}
	ss, err := s.auth.Sessions.New([]byte("admin"), true)
	if err != nil {
		t.Fatal(err)
	}
	admin := &http.Cookie{Name: auth.CookieName, Value: ss.ID}
	if rec := postSettings(h, "confirm", "http://localhost:9999", admin); rec.Code != http.StatusForbidden {
		t.Fatalf("different Origin: %d", rec.Code)
	}
	if rec := postSettings(h, "confirm", origin, admin); rec.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	if len(hooks.confirmed) != 1 || hooks.confirmed[0] != "client" {
		t.Fatalf("confirm did not arrive: %v", hooks.confirmed)
	}
	if rec := postSettings(h, "revert", origin, admin); rec.Code != http.StatusConflict {
		t.Fatalf("revert succeeded with nothing awaiting confirmation: %d", rec.Code)
	}
	hooks.trial = true
	if rec := postSettings(h, "revert", origin, admin); rec.Code != http.StatusOK || len(hooks.revert) != 1 {
		t.Fatalf("revert: %d %v", rec.Code, hooks.revert)
	}
}

func TestSessionExtraAndLive(t *testing.T) {
	hooks := &fakeHooks{trial: true, deadline: time.Now().Add(30 * time.Second)}
	cfg := base()
	cfg.Settings = hooks
	s := newTestServer(t, cfg)
	s.ApplyLive(Live{IdleTimeout: time.Minute, IdleWarn: 10 * time.Second, HostLayout: "jp",
		Client: ClientDefaults{LowLatency: false, CursorLocal: true, HUDDetails: true, TextMethod: "clipboard"}})
	ex := s.sessionExtra(true)
	if ex["host_layout"] != "jp" {
		t.Fatalf("host_layout %v", ex["host_layout"])
	}
	cd := ex["client_defaults"].(ClientDefaults)
	if cd.LowLatency || !cd.HUDDetails || cd.TextMethod != "clipboard" {
		t.Fatalf("client_defaults %+v", cd)
	}
	tr, ok := ex["settings_trial"].(map[string]any)
	if !ok || tr["remaining_ms"].(int64) <= 0 {
		t.Fatalf("settings_trial %v", ex["settings_trial"])
	}
	if _, ok := s.sessionExtra(false)["settings_trial"]; ok {
		t.Fatal("pending confirmation was shown to a non-admin device")
	}
	if l := s.liveNow(); l.IdleTimeout != time.Minute || l.Client.TextMethod != "clipboard" {
		t.Fatalf("live %+v", l)
	}
	// An invalid keyboard layout and an empty input method fall back to the defaults
	s.ApplyLive(Live{HostLayout: "xx"})
	if l := s.liveNow(); l.HostLayout != DefaultHostLayout || l.Client.TextMethod != "ibus" {
		t.Fatalf("did not fall back to defaults %+v", l)
	}
}
