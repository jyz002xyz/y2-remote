// Package auth handles WebAuthn (passkey) authentication, the credential store, enrollment tokens, sessions
// and failure limits. The HTTP API lives under /api/ (docs/ARCHITECTURE.md).
package auth

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
)

// CookieName is the name of the session cookie.
const CookieName = "y2_session"

// ceremonyTTL is the time allowed between the start and the completion of an enrollment or login.
const ceremonyTTL = 5 * time.Minute

// maxCeremonies is the maximum number of ceremonies in progress (begun but not finished) at once.
const maxCeremonies = 64

const maxBody = 64 << 10

// Config is the authentication configuration.
type Config struct {
	RPID    string
	RPName  string
	Origins []string // allowed Origins decided by AllowedOrigins (compared by exact match)
	// SessionExtra returns what /api/session tells logged-in clients only (host keyboard layout, client defaults, pending confirmation)
	SessionExtra func(admin bool) map[string]any

	// If PerSourceLimit is true, failures are counted per source IP (direct TLS listener).
	// If false, a single shared counter is used (serve setup, where every source appears as 127.0.0.1)
	PerSourceLimit bool
}

// Service holds the authentication API and its state.
type Service struct {
	cfg      Config
	wa       *webauthn.WebAuthn
	Store    *Store
	Tokens   *Tokens
	Sessions *Sessions
	Limiter  *Limiter
	audit    *audit.Log
	log      *slog.Logger
	now      func() time.Time

	mu         sync.Mutex
	ceremonies map[string]*ceremony
}

type ceremony struct {
	kind    string // "register" / "login"
	data    *webauthn.SessionData
	token   string // register only
	key     string // failure-count key
	expires time.Time
}

// owner is the WebAuthn user (the single fixed owner).
type owner struct {
	id    []byte
	creds []webauthn.Credential
}

func (o *owner) WebAuthnID() []byte                         { return o.id }
func (o *owner) WebAuthnName() string                       { return "owner" }
func (o *owner) WebAuthnDisplayName() string                { return "y2-remote owner" }
func (o *owner) WebAuthnCredentials() []webauthn.Credential { return o.creds }

// NewService creates a Service with the WebAuthn settings userVerification=required, residentKey=required, attestation=none.
func NewService(cfg Config, store *Store, al *audit.Log, log *slog.Logger) (*Service, error) {
	if len(cfg.Origins) == 0 {
		return nil, errors.New("no allowed Origins")
	}
	wa, err := webauthn.New(&webauthn.Config{
		RPID:                  cfg.RPID,
		RPDisplayName:         cfg.RPName,
		RPOrigins:             cfg.Origins,
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			RequireResidentKey: protocol.ResidentKeyRequired(),
			ResidentKey:        protocol.ResidentKeyRequirementRequired,
			UserVerification:   protocol.VerificationRequired,
		},
		Timeouts: webauthn.TimeoutsConfig{
			Login:        webauthn.TimeoutConfig{Enforce: true, Timeout: 2 * time.Minute, TimeoutUVD: 2 * time.Minute},
			Registration: webauthn.TimeoutConfig{Enforce: true, Timeout: 5 * time.Minute, TimeoutUVD: 5 * time.Minute},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("WebAuthn configuration: %w", err)
	}
	return &Service{
		cfg: cfg, wa: wa, Store: store, Tokens: NewTokens(), Sessions: NewSessions(), Limiter: NewLimiter(),
		audit: al, log: log, now: time.Now, ceremonies: map[string]*ceremony{},
	}, nil
}

// Origins returns the allowed Origins.
func (s *Service) Origins() []string { return slices.Clone(s.cfg.Origins) }

// OriginAllowed reports whether the Origin header exactly matches an allowed Origin.
func (s *Service) OriginAllowed(origin string) bool {
	return origin != "" && slices.Contains(s.cfg.Origins, origin)
}

// SecureCookie reports whether Set-Cookie should carry Secure.
// It does when the gateway itself received the request over TLS, and when the request comes from an allowed https
// Origin (serve setup, where tailscale serve terminates TLS).
func (s *Service) SecureCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	o := r.Header.Get("Origin")
	return strings.HasPrefix(o, "https://") && s.OriginAllowed(o)
}

// SessionFromRequest returns the valid session from the cookie (and updates its last-used time).
func (s *Service) SessionFromRequest(r *http.Request) (Session, bool) {
	c, err := r.Cookie(CookieName)
	if err != nil {
		return Session{}, false
	}
	return s.Sessions.Get(c.Value)
}

func (s *Service) owner() *owner {
	return &owner{id: s.Store.UserID(), creds: s.Store.Credentials()}
}

// EnrollURLs returns the enrollment URLs (one per allowed Origin). The token goes in the URL fragment so that it
// does not end up in server logs.
func (s *Service) EnrollURLs(token string) []string {
	out := make([]string, len(s.cfg.Origins))
	for i, o := range s.cfg.Origins {
		out[i] = o + "/enroll#token=" + token
	}
	return out
}

// IssueEnroll issues an enrollment token (called from the admin socket).
func (s *Service) IssueEnroll(admin bool, label string) (token string, e EnrollToken, err error) {
	if label != "" {
		if err := ValidateLabel(label); err != nil {
			return "", EnrollToken{}, err
		}
	}
	token, e, err = s.Tokens.Issue(admin, label)
	if err != nil {
		return "", EnrollToken{}, err
	}
	s.audit.Write("enroll_token_issued", map[string]any{"admin": admin, "label": label, "expires": e.Expires.UTC().Format(time.RFC3339), "rp_id": s.cfg.RPID})
	return token, e, nil
}

// Register registers the handlers under /api/.
func (s *Service) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/session", s.handleSession)
	mux.HandleFunc("POST /api/register/begin", s.post(s.handleRegisterBegin))
	mux.HandleFunc("POST /api/register/finish", s.post(s.handleRegisterFinish))
	mux.HandleFunc("POST /api/login/begin", s.post(s.handleLoginBegin))
	mux.HandleFunc("POST /api/login/finish", s.post(s.handleLoginFinish))
	mux.HandleFunc("POST /api/logout", s.post(s.handleLogout))
	mux.HandleFunc("GET /api/credentials", s.handleCredentials)
	mux.HandleFunc("POST /api/credentials/rename", s.post(s.handleRename))
	mux.HandleFunc("POST /api/credentials/delete", s.post(s.handleDelete))
}

// Post applies the common checks for state-changing APIs (post) to APIs from other packages.
func (s *Service) Post(h func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return s.post(h)
}

// post performs the common checks for state-changing APIs (exact Origin match, JSON, size).
// Together with the SameSite=Strict cookie, the Origin check prevents CSRF.
func (s *Service) post(h func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.OriginAllowed(r.Header.Get("Origin")) {
			writeErr(w, http.StatusForbidden, "forbidden_origin", "Origin not allowed")
			return
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			writeErr(w, http.StatusUnsupportedMediaType, "bad_content_type", "Send the request as JSON")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "Request too large")
			return
		}
		h(w, r, body)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, map[string]string{"error": code, "message": msg})
}

func strictJSON(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// ---- Keeping ceremonies (begin to finish) ----

func (s *Service) putCeremony(c *ceremony) (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(raw)
	c.expires = s.now().Add(ceremonyTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, v := range s.ceremonies {
		if now.After(v.expires) {
			delete(s.ceremonies, k)
		}
	}
	if len(s.ceremonies) >= maxCeremonies {
		return "", errors.New("too many authentications in progress")
	}
	s.ceremonies[id] = c
	return id, nil
}

// takeCeremony takes a ceremony out and deletes it (one use only).
func (s *Service) takeCeremony(id, kind string) *ceremony {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.ceremonies[id]
	delete(s.ceremonies, id)
	if c == nil || c.kind != kind || s.now().After(c.expires) {
		return nil
	}
	return c
}

// ---- Recording failures ----

// sourceKey returns the unit by which failures are counted (Config.PerSourceLimit).
func (s *Service) sourceKey(r *http.Request) string {
	if !s.cfg.PerSourceLimit {
		return GlobalKey
	}
	return SourceKey(r.RemoteAddr)
}

func (s *Service) checkLocked(w http.ResponseWriter, key string) bool {
	if ok, wait := s.Limiter.Allowed(key); !ok {
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "locked", fmt.Sprintf("Too many failures; try again in %d seconds", int(wait.Seconds())+1))
		return true
	}
	return false
}

func (s *Service) fail(w http.ResponseWriter, r *http.Request, key, event, reason string, err error) {
	locked := s.Limiter.Fail(key)
	fields := map[string]any{"reason": reason, "source": key, "remote": r.RemoteAddr}
	s.audit.Write(event, fields)
	s.log.Warn("authentication failed", "event", event, "reason", reason, "source", key, "err", err)
	if locked {
		s.audit.Write("lockout", map[string]any{"source": key, "seconds": int(LockoutPeriod.Seconds())})
		s.log.Warn("locked out after repeated failures", "source", key, "period", LockoutPeriod)
	}
	writeErr(w, http.StatusForbidden, "auth_failed", "Authentication failed")
}

func (s *Service) startSession(w http.ResponseWriter, r *http.Request, credID []byte, admin bool) (Session, error) {
	// Replace any existing session (prevents session fixation)
	if c, err := r.Cookie(CookieName); err == nil {
		s.Sessions.Revoke(c.Value)
	}
	ss, err := s.Sessions.New(credID, admin)
	if err != nil {
		return Session{}, err
	}
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: ss.ID, Path: "/",
		MaxAge: int(SessionTTL.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode,
		Secure: s.SecureCookie(r),
	})
	return ss, nil
}

// ---- Handlers ----

func (s *Service) handleSession(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.SessionFromRequest(r)
	res := map[string]any{
		"authenticated": ok,
		"admin":         ok && ss.Admin,
		"admin_fresh":   ok && s.Sessions.AdminFresh(ss),
		"rp_id":         s.cfg.RPID,
		"registered":    len(s.Store.Records()) > 0,
	}
	if ok && s.cfg.SessionExtra != nil {
		for k, v := range s.cfg.SessionExtra(ss.Admin) {
			res[k] = v
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Service) handleRegisterBegin(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	if s.checkLocked(w, key) {
		return
	}
	var req struct {
		Token string `json:"token"`
	}
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	tok, ok := s.Tokens.Lookup(req.Token)
	if !ok {
		s.fail(w, r, key, "register_failure", "invalid_token", nil)
		return
	}
	excl := webauthn.Credentials(s.Store.Credentials()).CredentialDescriptors()
	opts, data, err := s.wa.BeginRegistration(s.owner(),
		webauthn.WithExclusions(excl),
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation))
	if err != nil {
		s.log.Error("cannot begin registration", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot begin registration")
		return
	}
	id, err := s.putCeremony(&ceremony{kind: "register", data: data, token: req.Token, key: key})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "busy", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts, "label": tok.Label, "admin": tok.Admin})
}

type finishReq struct {
	Ceremony   string          `json:"ceremony"`
	Credential json.RawMessage `json:"credential"`
}

func (s *Service) handleRegisterFinish(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	if s.checkLocked(w, key) {
		return
	}
	var req finishReq
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	c := s.takeCeremony(req.Ceremony, "register")
	if c == nil {
		s.fail(w, r, key, "register_failure", "unknown_ceremony", nil)
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(req.Credential)
	if err != nil {
		s.fail(w, r, key, "register_failure", "parse", err)
		return
	}
	cred, err := s.wa.CreateCredential(s.owner(), *c.data, parsed)
	if err != nil {
		s.fail(w, r, key, "register_failure", "verify", err)
		return
	}
	// Consume the token only after verification (of concurrent enrollments with the same token, only one succeeds)
	tok, ok := s.Tokens.Consume(c.token)
	if !ok {
		s.fail(w, r, key, "register_failure", "token_expired_or_used", nil)
		return
	}
	label := tok.Label
	if label == "" {
		label = "Passkey " + s.now().Format("2006-01-02 15:04")
	}
	if err := s.Store.Add(Record{Credential: *cred, Label: label, Admin: tok.Admin}); err != nil {
		s.log.Error("cannot save credential", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot save the credential")
		return
	}
	s.Limiter.Success(key)
	ss, err := s.startSession(w, r, cred.ID, tok.Admin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot create a session")
		return
	}
	s.audit.Write("register_success", map[string]any{
		"credential": EncodeID(cred.ID), "label": label, "admin": tok.Admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("passkey registered", "label", label, "admin", tok.Admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "admin": tok.Admin, "label": label})
}

func (s *Service) handleLoginBegin(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	if s.checkLocked(w, key) {
		return
	}
	var req struct{}
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	opts, data, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		s.log.Error("cannot begin login", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot begin login")
		return
	}
	id, err := s.putCeremony(&ceremony{kind: "login", data: data, key: key})
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "busy", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts})
}

func (s *Service) handleLoginFinish(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	if s.checkLocked(w, key) {
		return
	}
	var req finishReq
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	c := s.takeCeremony(req.Ceremony, "login")
	if c == nil {
		s.fail(w, r, key, "login_failure", "unknown_ceremony", nil)
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(req.Credential)
	if err != nil {
		s.fail(w, r, key, "login_failure", "parse", err)
		return
	}
	o := s.owner()
	cred, err := s.wa.ValidateDiscoverableLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		if !bytes.Equal(userHandle, o.id) {
			return nil, errors.New("unknown user handle")
		}
		return o, nil
	}, *c.data, parsed)
	if err != nil {
		s.fail(w, r, key, "login_failure", "verify", err)
		return
	}
	rec, ok := s.Store.Get(cred.ID)
	if !ok {
		s.fail(w, r, key, "login_failure", "unknown_credential", nil)
		return
	}
	regressed, err := s.Store.UpdateAfterLogin(cred)
	if err != nil {
		s.log.Error("cannot update credential", "err", err)
	}
	if regressed {
		// Not rejected, because synced passkeys may keep the counter at 0
		s.log.Warn("signature counter went backwards (warning only)", "label", rec.Label, "stored", rec.Credential.Authenticator.SignCount, "got", cred.Authenticator.SignCount)
		s.audit.Write("sign_count_regressed", map[string]any{"credential": rec.ID(), "label": rec.Label,
			"stored": rec.Credential.Authenticator.SignCount, "got": cred.Authenticator.SignCount})
	}
	s.Limiter.Success(key)
	ss, err := s.startSession(w, r, cred.ID, rec.Admin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot create a session")
		return
	}
	s.audit.Write("login_success", map[string]any{
		"credential": rec.ID(), "label": rec.Label, "admin": rec.Admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("logged in", "label", rec.Label, "admin", rec.Admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "admin": rec.Admin, "label": rec.Label})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request, _ []byte) {
	if c, err := r.Cookie(CookieName); err == nil && s.Sessions.Revoke(c.Value) {
		s.audit.Write("logout", map[string]any{"session": audit.Ref(c.Value), "remote": r.RemoteAddr})
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: s.SecureCookie(r)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// requireFreshAdmin checks the precondition for admin operations (a session authenticated with an admin credential
// within the last 5 minutes).
func (s *Service) requireFreshAdmin(w http.ResponseWriter, r *http.Request) (Session, bool) {
	ss, ok := s.SessionFromRequest(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "Please log in")
		return Session{}, false
	}
	if !ss.Admin {
		writeErr(w, http.StatusForbidden, "not_admin", "Log in with an admin passkey")
		return Session{}, false
	}
	if !s.Sessions.AdminFresh(ss) {
		writeErr(w, http.StatusForbidden, "reauth_required", "Re-authenticate before admin operations (within 5 minutes)")
		return Session{}, false
	}
	return ss, true
}

type credentialView struct {
	ID         string    `json:"id"`
	Label      string    `json:"label"`
	Admin      bool      `json:"admin"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	Current    bool      `json:"current"`
	SignCount  uint32    `json:"sign_count"`
	Backup     bool      `json:"backup_eligible"`
}

func (s *Service) handleCredentials(w http.ResponseWriter, r *http.Request) {
	ss, ok := s.requireFreshAdmin(w, r)
	if !ok {
		return
	}
	recs := s.Store.Records()
	out := make([]credentialView, 0, len(recs))
	for _, rec := range recs {
		out = append(out, credentialView{
			ID: rec.ID(), Label: rec.Label, Admin: rec.Admin, CreatedAt: rec.CreatedAt, LastUsedAt: rec.LastUsedAt,
			Current: bytes.Equal(rec.Credential.ID, ss.CredID), SignCount: rec.Credential.Authenticator.SignCount,
			Backup: rec.Credential.Flags.BackupEligible,
		})
	}
	s.audit.Write("admin_list", map[string]any{"session": audit.Ref(ss.ID)})
	writeJSON(w, http.StatusOK, map[string]any{"credentials": out, "rp_id": s.cfg.RPID})
}

func decodeID(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) == 0 || len(b) > 1023 {
		return nil, errors.New("invalid credential ID")
	}
	return b, nil
}

func (s *Service) handleRename(w http.ResponseWriter, r *http.Request, body []byte) {
	ss, ok := s.requireFreshAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		ID    string `json:"id"`
		Label string `json:"label"`
	}
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	id, err := decodeID(req.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	old, _ := s.Store.Get(id)
	if err := s.Store.Rename(id, req.Label); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, ErrNotFound) {
			status = http.StatusNotFound
		}
		writeErr(w, status, "rename_failed", err.Error())
		return
	}
	s.audit.Write("admin_rename", map[string]any{"session": audit.Ref(ss.ID), "credential": req.ID, "old_label": old.Label, "label": req.Label})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request, body []byte) {
	ss, ok := s.requireFreshAdmin(w, r)
	if !ok {
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	id, err := decodeID(req.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	rec, err := s.Store.Delete(id)
	switch {
	case errors.Is(err, ErrLastAdmin):
		s.audit.Write("admin_delete_refused", map[string]any{"session": audit.Ref(ss.ID), "credential": req.ID, "reason": "last_admin"})
		writeErr(w, http.StatusConflict, "last_admin", err.Error())
		return
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not_found", err.Error())
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot delete")
		return
	}
	n := s.Sessions.RevokeCredential(id)
	s.audit.Write("admin_delete", map[string]any{"session": audit.Ref(ss.ID), "credential": req.ID, "label": rec.Label, "admin": rec.Admin, "revoked_sessions": n})
	s.log.Info("passkey deleted", "label", rec.Label)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked_sessions": n})
}
