package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/prefs"
)

// The gesture settings (internal/prefs). GET /api/prefs returns those of the passkey this session logged in with, by
// platform; POST /api/prefs ({"platform": "linux", "prefs": {"tap3": "none"}}) replaces them for one platform and
// returns what was kept. Which passkey it is comes from the session only, never from the request. The audit log and the
// log name the settings that changed, not their values.

func (s *Server) handlePrefsGet(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.auth.SessionFromRequest(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
		return
	}
	if s.prefs == nil {
		writeJSONError(w, http.StatusConflict, "no_prefs", "gesture settings are not kept by this gateway")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "prefs": s.prefs.Get(auth.EncodeID(ss.CredID))})
}

func (s *Server) handlePrefsSave(w http.ResponseWriter, r *http.Request, body []byte) {
	ss, ok := s.auth.SessionFromRequest(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
		return
	}
	if s.prefs == nil {
		writeJSONError(w, http.StatusConflict, "no_prefs", "gesture settings are not kept by this gateway")
		return
	}
	var req struct {
		Platform string      `json:"platform"`
		Prefs    prefs.Prefs `json:"prefs"`
	}
	if err := json.Unmarshal(body, &req); err != nil || req.Prefs == nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "not gesture settings")
		return
	}
	id := auth.EncodeID(ss.CredID)
	kept, changed, err := s.prefs.Save(id, req.Platform, req.Prefs)
	switch {
	case errors.Is(err, prefs.ErrPlatform):
		writeJSONError(w, http.StatusBadRequest, "bad_request", "unknown platform")
		return
	case errors.Is(err, prefs.ErrBusy):
		writeJSONError(w, http.StatusTooManyRequests, "too_many", "too many saves")
		return
	case err != nil:
		s.log.Warn("cannot save the gesture settings", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "prefs_failed", "the gesture settings could not be saved")
		return
	}
	// The passkey may have been deleted since the session was checked. Deleting removes it from the store first, so
	// either forgetPrefs comes after this save, or it is found missing here
	if _, ok := s.auth.Store.Get(ss.CredID); !ok {
		s.forgetPrefs(ss.CredID)
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
		return
	}
	if len(changed) > 0 {
		s.audit.Write("prefs_changed", map[string]any{"session": audit.Ref(ss.ID), "credential": id, "platform": req.Platform, "changed": changed})
		s.log.Info("gesture settings changed", "session", audit.Ref(ss.ID), "platform", req.Platform, "changed", changed)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "prefs": kept})
}

// credentialIDs lists the passkeys of a store.
func credentialIDs(store *auth.Store) []string {
	var ids []string
	for _, r := range store.Records() {
		ids = append(ids, r.ID())
	}
	return ids
}

// forgetPrefs removes the settings of a deleted passkey.
func (s *Server) forgetPrefs(credID []byte) {
	if s.prefs == nil {
		return
	}
	if err := s.prefs.Forget(auth.EncodeID(credID)); err != nil {
		s.log.Warn("cannot remove the gesture settings of a deleted passkey", "err", err)
	}
}
