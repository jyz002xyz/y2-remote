package server

import (
	"encoding/json"
	"net/http"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/diag"
)

// handleDiag keeps the input diagnostics a logged-in page sends ("Save diagnostics" in the HUD; POST /api/diag).
// What is kept is cleaned again by internal/diag (never typed text). The log says only that a save happened.
func (s *Server) handleDiag(w http.ResponseWriter, r *http.Request, body []byte) {
	ss, ok := s.auth.SessionFromRequest(r)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "unauthenticated", "please log in")
		return
	}
	if s.diag == nil {
		writeJSONError(w, http.StatusConflict, "no_diag", "diagnostics are not kept by this gateway")
		return
	}
	var req diag.Request
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "bad_request", "not diagnostics")
		return
	}
	n, err := s.diag.Save(req, audit.Ref(ss.ID), s.webVersion())
	if err != nil {
		s.log.Warn("cannot save diagnostics", "err", err)
		writeJSONError(w, http.StatusInternalServerError, "diag_failed", "the diagnostics could not be saved")
		return
	}
	s.log.Info("diagnostics saved", "session", audit.Ref(ss.ID), "events", n, "path", s.diag.Path())
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "events": n})
}
