package server

import (
	"encoding/json"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"net/http"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// The server-side part of settings changes (docs/SETTINGS.md): settings applied immediately (Live), and the API
// (/api/settings/*) a client uses to confirm or revert a change while it awaits confirmation.

// ClientDefaults are the defaults for per-device settings, used for items the device has not changed
// (client_defaults in /api/session).
type ClientDefaults struct {
	LowLatency  bool   `json:"low_latency"`
	CursorLocal bool   `json:"cursor_local"`
	HUDDetails  bool   `json:"hud_details"`
	TextMethod  string `json:"text_method"`
	// Language is the UI language of the browser client: "auto" (follow the browser), "en" or "ja".
	Language string `json:"language"`
}

// DefaultClientDefaults are the built-in defaults for per-device settings.
var DefaultClientDefaults = ClientDefaults{LowLatency: true, CursorLocal: true, HUDDetails: false, TextMethod: ipc.TextMethodIBus, Language: "auto"}

// Live holds settings applied without a restart. They take effect for new connections.
type Live struct {
	IdleTimeout, IdleWarn time.Duration
	HostLayout            string
	Client                ClientDefaults
}

// Info is the current state used for status.
type Info struct {
	URLs    []string // URLs that can be opened (allowed Origins)
	Listen  string   // address actually listened on
	ICE     string   // ICE address
	Clients int      // connected screen-sharing clients
	Helper  bool     // whether the helper is connected
}

// SettingsHooks expose the pending-confirmation state and confirm/revert from clients (connects the Manager in
// gateway/internal/settings).
type SettingsHooks interface {
	TrialDeadline() (time.Time, bool)
	Confirm(by string) error
	// RevertAndRestart reverts to the previous settings and restarts shortly afterwards (so the HTTP response can be sent)
	RevertAndRestart(by string) error
}

// ApplyLive applies the immediate settings (for new connections).
func (s *Server) ApplyLive(l Live) {
	if l.HostLayout == "" || !validHostLayouts[l.HostLayout] {
		l.HostLayout = DefaultHostLayout
	}
	if l.Client.TextMethod == "" {
		l.Client.TextMethod = ipc.TextMethodIBus
	}
	s.live.Store(&l)
}

func (s *Server) liveNow() Live {
	if l := s.live.Load(); l != nil {
		return *l
	}
	// A Server built without New (tests) uses the Config values
	l := Live{IdleTimeout: s.cfg.IdleTimeout, IdleWarn: s.cfg.IdleWarn, HostLayout: s.cfg.HostLayout, Client: DefaultClientDefaults}
	if l.HostLayout == "" {
		l.HostLayout = DefaultHostLayout
	}
	return l
}

// Info returns the current state.
func (s *Server) Info() Info {
	s.mu.Lock()
	clients := s.clients
	s.mu.Unlock()
	i := Info{URLs: s.plan.Origins, Listen: s.cfg.Listen, Clients: clients}
	if s.engine != nil {
		i.ICE = s.engine.Addr()
	}
	if s.link != nil {
		i.Helper = s.link.Status().Connected
	}
	return i
}

// sessionExtra is what gets added to /api/session for a logged-in client. A pending confirmation is shown only to admins.
func (s *Server) sessionExtra(admin bool) map[string]any {
	l := s.liveNow()
	res := map[string]any{"host_layout": l.HostLayout, "client_defaults": l.Client}
	if admin && s.cfg.Settings != nil {
		if d, ok := s.cfg.Settings.TrialDeadline(); ok {
			res["settings_trial"] = map[string]any{
				"deadline":     d.UTC().Format(time.RFC3339),
				"remaining_ms": max(time.Until(d).Milliseconds(), 0),
			}
		}
	}
	return res
}

// handleSettings confirms or reverts a pending change (POST /api/settings/confirm and revert). Requires a login with an
// admin passkey, an exact Origin match, and JSON.
func (s *Server) handleSettings(revert bool) func(http.ResponseWriter, *http.Request, []byte) {
	return func(w http.ResponseWriter, r *http.Request, _ []byte) {
		ss, ok := s.auth.SessionFromRequest(r)
		if !ok {
			writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
			return
		}
		if !ss.Admin {
			writeJSONError(w, http.StatusForbidden, "admin_required", "only a device logged in with an admin passkey can confirm or revert settings changes")
			return
		}
		if s.cfg.Settings == nil {
			writeJSONError(w, http.StatusConflict, "no_trial", "no change is awaiting confirmation")
			return
		}
		var err error
		if revert {
			err = s.cfg.Settings.RevertAndRestart("client")
		} else {
			err = s.cfg.Settings.Confirm("client")
		}
		if err != nil {
			writeJSONError(w, http.StatusConflict, "no_trial", err.Error())
			return
		}
		s.log.Info("client "+map[bool]string{false: "confirmed", true: "reverted"}[revert]+" the settings change", "session", audit.Ref(ss.ID))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	}
}

func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}
