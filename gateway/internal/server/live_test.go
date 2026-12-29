package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeHooks struct {
	deadline          time.Time
	trial             bool
	confirmed, revert []string
	broken            error // the settings file cannot be written
}

func (f *fakeHooks) TrialDeadline() (time.Time, bool) { return f.deadline, f.trial }
func (f *fakeHooks) RevertFailed() bool               { return f.broken != nil }
func (f *fakeHooks) Edited() bool                     { return errors.Is(f.broken, ErrEdited) }
func (f *fakeHooks) Confirm(by string) error {
	if !f.trial {
		return ErrNoTrial
	}
	if f.broken != nil {
		return f.broken
	}
	f.confirmed = append(f.confirmed, by)
	f.trial = false
	return nil
}
func (f *fakeHooks) RevertAndRestart(by string) error {
	if !f.trial {
		return ErrNoTrial
	}
	if f.broken != nil {
		return f.broken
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
	addSession(req, c)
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
	admin := loginAs(t, s, "admin", true)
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

// When the settings file cannot be written, the client is told so (not "nothing is awaiting confirmation"), without
// the path or the system's error text, and the session says that restoring failed.
func TestSettingsAPIWriteFails(t *testing.T) {
	hooks := &fakeHooks{trial: true, deadline: time.Now().Add(-time.Second), broken: errors.New("/home/u/gateway.conf: no space")}
	cfg := base()
	cfg.Settings = hooks
	s := newTestServer(t, cfg)
	admin := loginAs(t, s, "admin", true)
	for action, code := range map[string]string{"confirm": "confirm_failed", "revert": "revert_failed"} {
		rec := postSettings(s.Handler(), action, "http://localhost:8443", admin)
		if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), `"`+code+`"`) {
			t.Errorf("%s: %d %s", action, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "gateway.conf") {
			t.Errorf("%s: the answer names the file: %s", action, rec.Body)
		}
	}
	tr, ok := s.sessionExtra(true)["settings_trial"].(map[string]any)
	if !ok || tr["revert_failed"] != true || tr["remaining_ms"].(int64) != 0 {
		t.Fatalf("settings_trial %v", tr)
	}
	hooks.broken = nil
	ex := s.sessionExtra(true)
	if tr := ex["settings_trial"].(map[string]any); tr["revert_failed"] != false {
		t.Fatalf("settings_trial %v", tr)
	}
	if ex["settings_edited"] != nil {
		t.Fatal("settings_edited without an edited file")
	}
	// The file was edited, and the change goes on: admins are told
	hooks.trial, hooks.broken = false, ErrEdited
	if s.sessionExtra(true)["settings_edited"] != true || s.sessionExtra(false)["settings_edited"] != nil {
		t.Fatal("settings_edited is for admins")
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
