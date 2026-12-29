package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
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
	// HostLayoutSet is true when host-layout is configured (a settings file or the command line). When false, the
	// layout the helper found on the host (HELLO host_layout) is used if it is one the client knows (see hostLayout)
	HostLayoutSet bool
	Client        ClientDefaults
	// Clip is the server's clipboard sharing policy (docs/CLIPBOARD.md section 3). The zero value means
	// DefaultClipPolicy. Applied to connected clients at once
	Clip ipc.ClipPolicy
}

// DefaultClipPolicy is the built-in clipboard sharing policy (decision D11): both directions, all kinds; text 1 MiB,
// images 32 MiB, files 256 MiB each, 20 files and 1 GiB per transfer, 8 MiB/s.
var DefaultClipPolicy = ipc.ClipPolicy{
	ToHost: []string{ipc.ClipText, ipc.ClipImage, ipc.ClipFile}, ToClient: []string{ipc.ClipText, ipc.ClipImage, ipc.ClipFile},
	MaxText: 1 << 20, MaxImage: 32 << 20, MaxFile: 256 << 20, MaxFiles: 20, MaxTotal: 1 << 30, Rate: 8 << 20,
}

// copyClipPolicy returns p with its own copies of the lists (never nil).
func copyClipPolicy(p ipc.ClipPolicy) ipc.ClipPolicy {
	p.ToHost = append([]string{}, p.ToHost...)
	p.ToClient = append([]string{}, p.ToClient...)
	return p
}

// HostLayoutInfo is the keyboard layout in use and how it was chosen (host_layout_info in /api/session and in the
// helper notice to the client; logged when it changes).
type HostLayoutInfo struct {
	Layout string `json:"layout"` // the layout the key input field converts to (us or jp)
	// Source is "config" (host-layout is configured), "helper" (found on the host) or "default" (neither)
	Source string `json:"source"`
	// Detected is what the helper found (empty if the helper is not connected or could not tell), DetectedFrom where
	Detected     string `json:"detected,omitempty"`
	DetectedFrom string `json:"detected_from,omitempty"`
	// Mismatch is true when the configured layout differs from the one found on the host
	Mismatch bool `json:"mismatch"`
	// Unsupported is true when the host's layout is not one the client can convert to (gb, us+dvorak, ...)
	Unsupported bool `json:"unsupported"`
}

// resolveHostLayout chooses the layout from the live settings and what the helper found.
func resolveHostLayout(l Live, detected, from string) HostLayoutInfo {
	i := HostLayoutInfo{Layout: l.HostLayout, Source: "config", Detected: detected, DetectedFrom: from}
	known := validHostLayouts[detected]
	switch {
	case l.HostLayoutSet:
		i.Mismatch = known && detected != l.HostLayout
		i.Unsupported = detected != "" && !known
	case known:
		i.Layout, i.Source = detected, "helper"
	default:
		i.Source = "default"
		i.Unsupported = detected != ""
	}
	if !validHostLayouts[i.Layout] {
		i.Layout = DefaultHostLayout
	}
	return i
}

// hostLayout returns the layout in use now (the live settings and the connected helper's report).
func (s *Server) hostLayout() HostLayoutInfo {
	var detected, from string
	if s.link != nil && !s.lowTrust() {
		if st := s.link.Status(); st.Connected {
			detected, from = st.Hello.HostLayout, st.Hello.HostLayoutFrom
		}
	}
	return resolveHostLayout(s.liveNow(), detected, from)
}

// logHostLayout logs the layout in use when it (or the mismatch) changes: a warning when the configured layout
// differs from the host's, or when the host's layout is not supported.
func (s *Server) logHostLayout() {
	i := s.hostLayout()
	key := fmt.Sprintf("%+v", i)
	if prev, _ := s.layoutLogged.Swap(key).(string); prev == key {
		return
	}
	args := []any{"layout", i.Layout, "source", i.Source, "detected", i.Detected, "detected_from", i.DetectedFrom}
	switch {
	case i.Mismatch:
		s.log.Warn("host-layout differs from the host's keyboard layout; the key input field uses the configured one", args...)
	case i.Unsupported:
		s.log.Warn("the host's keyboard layout is not supported by the key input field (us or jp); using "+i.Layout, args...)
	default:
		s.log.Info("host keyboard layout", args...)
	}
}

// Info is the current state used for status.
type Info struct {
	URLs    []string // URLs that can be opened (allowed Origins)
	Listen  string   // address actually listened on
	ICE     string   // ICE address
	Clients int      // connected screen-sharing clients
	Helper  bool     // whether the helper is connected
	Sound   bool     // whether a device receives the sound of the host now

	Passkeys int // registered passkeys for the RP ID

	Network      string // the allowed network ("" unless listening on one)
	NetworkState string // "open", or why it is closed (vpnnet.Reason and network.go)
	TailnetState string // likewise for Tailscale (tailport.go); "" unless listening there and on the allowed network
}

// ErrNoTrial means there is no settings change awaiting confirmation (Confirm and RevertAndRestart of SettingsHooks).
var ErrNoTrial = errors.New("no change is awaiting confirmation")

// ErrEdited means that a change was not reverted because the settings file was edited after it. The change is no longer
// pending (RevertAndRestart of SettingsHooks).
var ErrEdited = errors.New("the settings file was edited after the change, so it was left as it is; the change is no longer pending")

// SettingsHooks expose the pending-confirmation state and confirm/revert from clients (connects the Manager in
// gateway/internal/settings).
type SettingsHooks interface {
	TrialDeadline() (time.Time, bool)
	// RevertFailed reports whether the previous settings could not be restored so far
	RevertFailed() bool
	// Edited reports whether a change goes on without having been confirmed, because the settings file was edited after it
	Edited() bool
	Confirm(by string) error
	// RevertAndRestart reverts to the previous settings and restarts shortly afterwards (so the HTTP response can be sent)
	RevertAndRestart(by string) error
}

// ApplyLive applies the immediate settings (for new connections) and logs the host keyboard layout if it changed.
func (s *Server) ApplyLive(l Live) {
	s.storeLive(l)
	s.logHostLayout()
	// The clipboard policy and the host layout reach the client and the helper at once
	s.pushClipPolicy()
	s.sendHostLayout()
}

// storeLive stores the immediate settings without logging. New uses it for the values from the command line, which do
// not say yet whether host-layout is configured (the settings manager applies that next)
func (s *Server) storeLive(l Live) {
	if l.HostLayout == "" || !validHostLayouts[l.HostLayout] {
		l.HostLayout = DefaultHostLayout
	}
	if l.Client.TextMethod == "" {
		l.Client.TextMethod = ipc.TextMethodIBus
	}
	if l.Clip.Validate() != nil {
		l.Clip = DefaultClipPolicy
	}
	l.Clip = copyClipPolicy(l.Clip)
	s.live.Store(&l)
}

func (s *Server) liveNow() Live {
	if l := s.live.Load(); l != nil {
		return *l
	}
	// A Server built without New (tests) uses the Config values
	l := Live{IdleTimeout: s.cfg.IdleTimeout, IdleWarn: s.cfg.IdleWarn, HostLayout: s.cfg.HostLayout, Client: DefaultClientDefaults,
		Clip: copyClipPolicy(DefaultClipPolicy)}
	if l.HostLayout == "" {
		l.HostLayout = DefaultHostLayout
	}
	return l
}

// Info returns the current state.
func (s *Server) Info() Info {
	s.mu.Lock()
	i := Info{URLs: s.plan.Origins, Listen: s.cfg.Listen, Clients: s.clients, Sound: s.soundOn}
	s.mu.Unlock()
	i.Sound = i.Sound && s.soundWanted()
	if s.auth != nil {
		i.Passkeys = s.auth.Store.Count()
	}
	if e := s.engine.Load(); e != nil {
		i.ICE = e.Addr()
	}
	if s.gate != nil {
		i.Network, i.NetworkState = s.plan.Network.String(), s.gate.status()
	}
	if s.tail != nil {
		i.TailnetState = s.tail.status()
	}
	if s.link != nil {
		i.Helper = s.link.Status().Connected
	}
	return i
}

// sessionExtra is what gets added to /api/session for a logged-in client. A pending confirmation is shown only to admins.
func (s *Server) sessionExtra(admin bool) map[string]any {
	l := s.liveNow()
	hl := s.hostLayout()
	res := map[string]any{"host_layout": hl.Layout, "host_layout_info": hl, "client_defaults": l.Client, "web_version": s.webVersion(), "dicts": s.dictionaries(), "conv": s.convAvailable()}
	if s.soundAllowed() {
		res["sound"] = true // the page offers an audio line, so that sound can start without a new negotiation
	}
	if s.cfg.ShellSocket != "" {
		res["shell"] = true // terminals can be asked for (whether this passkey may open one, the service decides)
	}
	if s.plan.Tailnet {
		res["two_networks"] = true // a device may move from one to the other while connected
	}
	if admin && s.cfg.Settings != nil {
		if s.cfg.Settings.Edited() {
			res["settings_edited"] = true
		}
		if d, ok := s.cfg.Settings.TrialDeadline(); ok {
			res["settings_trial"] = map[string]any{
				"deadline":     d.UTC().Format(time.RFC3339),
				"remaining_ms": max(time.Until(d).Milliseconds(), 0),
				// the previous settings could not be restored; the gateway tries again
				"revert_failed": s.cfg.Settings.RevertFailed(),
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
		switch {
		case errors.Is(err, ErrNoTrial):
			writeJSONError(w, http.StatusConflict, "no_trial", err.Error())
			return
		case errors.Is(err, ErrEdited):
			writeJSONError(w, http.StatusConflict, "edited", err.Error())
			return
		case err != nil && revert: // the change is still pending
			s.log.Error("a client could not revert the settings change", "session", audit.Ref(ss.ID), "err", err)
			writeJSONError(w, http.StatusInternalServerError, "revert_failed", "the previous settings could not be restored")
			return
		case err != nil:
			s.log.Error("a client could not confirm the settings change", "session", audit.Ref(ss.ID), "err", err)
			writeJSONError(w, http.StatusInternalServerError, "confirm_failed", "the settings change could not be confirmed")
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
