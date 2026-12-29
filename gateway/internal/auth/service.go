// Package auth handles WebAuthn (passkey) authentication, the credential store, enrollment tokens, sessions
// and failure limits. The HTTP API lives under /api/ (docs/ARCHITECTURE.md).
package auth

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
)

// Session cookie names. Over TLS (or from an https Origin) the cookie carries the __Host- prefix, which makes the
// browser accept it only with Secure, Path=/ and no Domain.
const (
	CookieName       = "y2_session"
	SecureCookieName = "__Host-y2_session"
)

// The second session secret (Session.Binding) travels in this header for API requests, and for the WebSocket as a
// subprotocol "y2-binding.<value>" offered next to WSProtocol (browsers cannot set headers on a WebSocket).
const (
	BindingHeader   = "X-Y2-Binding"
	WSProtocol      = "y2-remote.v1"
	WSBindingPrefix = "y2-binding."
)

// ceremonyTTL is the time allowed between the start and the completion of an enrollment or login.
const ceremonyTTL = 5 * time.Minute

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
	// VPN is the range of the VPN the gateway listens on, if any: each address in it is a source (netutil.Source)
	VPN netip.Prefix

	// Selftest reports, through /api/session, that the browser client may run its built-in selftests (development
	// and CI only; the gateway's -dev-selftest flag)
	Selftest bool
}

// Service holds the authentication API and its state.
type Service struct {
	cfg      Config
	wa       *webauthn.WebAuthn
	Store    *Store
	Tokens   *Tokens
	Sessions *Sessions
	Limiter  *Limiter
	OnDelete func(credID []byte) // called after a passkey was deleted and its sessions revoked (set before serving)
	audit    *audit.Log
	log      *slog.Logger
	now      func() time.Time

	// Ceremonies (begin to finish) are not stored on the server: their state is sealed with sealKey and handed to the
	// client, so unauthenticated requests cannot fill server memory. used remembers the challenges of ceremonies that
	// completed successfully, so that each one is used only once.
	sealKey cipher.AEAD
	mu      sync.Mutex
	used    map[string]time.Time

	failures *failureLog
}

type ceremony struct {
	Kind    string                `json:"k"` // "register" / "login"
	Data    *webauthn.SessionData `json:"d"`
	Token   string                `json:"t,omitempty"` // register only
	Expires time.Time             `json:"e"`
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
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &Service{
		cfg: cfg, wa: wa, Store: store, Tokens: NewTokens(), Sessions: NewSessions(), Limiter: NewLimiter(),
		audit: al, log: log, now: time.Now, sealKey: aead, used: map[string]time.Time{},
	}
	s.failures = newFailureLog(func(n, sources int, most map[string]int) {
		s.audit.Write("failures_omitted", map[string]any{"count": n, "sources": sources, "most": most})
		s.log.Warn("authentication failures were not logged one by one", "count", n, "sources", sources, "most", most)
	})
	return s, nil
}

// FlushFailures writes the number of failures that have not been written one by one. Call it before the audit log is
// closed.
func (s *Service) FlushFailures() { s.failures.flush(s.Limiter.TakeAllRefused()) }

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

// sessionCookie returns the session cookie value (the __Host- form first).
func sessionCookie(r *http.Request) string {
	for _, n := range []string{SecureCookieName, CookieName} {
		if c, err := r.Cookie(n); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

// SessionFromCookie returns the valid session from the cookie alone (without updating its last-used time). It is only
// for choosing which page to serve on a navigation (which cannot carry the binding); API requests and the WebSocket
// use SessionFromRequest.
func (s *Service) SessionFromCookie(r *http.Request) (Session, bool) {
	return s.Sessions.Peek(sessionCookie(r))
}

// RequestBinding returns the second session secret sent with the request: the X-Y2-Binding header, or for a
// WebSocket the "y2-binding.<value>" subprotocol.
func RequestBinding(r *http.Request) string {
	if b := r.Header.Get(BindingHeader); b != "" {
		return b
	}
	for _, h := range r.Header.Values("Sec-WebSocket-Protocol") {
		for p := range strings.SplitSeq(h, ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), WSBindingPrefix); ok {
				return v
			}
		}
	}
	return ""
}

// SessionFromRequest returns the valid session of an API request or WebSocket (and updates its last-used time).
// Besides the cookie, it requires the session's binding, and if the request carries an Origin header, that it is
// the Origin the session was issued to.
func (s *Service) SessionFromRequest(r *http.Request) (Session, bool) {
	if o := r.Header.Get("Origin"); o != "" {
		if ss, ok := s.Sessions.Peek(sessionCookie(r)); ok && ss.Origin != "" && o != ss.Origin {
			return Session{}, false
		}
	}
	return s.Sessions.GetBound(sessionCookie(r), RequestBinding(r))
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

// IssueEnroll issues an enrollment token (called from the admin socket). With first, the passkey becomes an
// administrator if it is the first one, and an earlier token of this kind is no longer valid. The Admin that is
// returned says what applies now.
func (s *Service) IssueEnroll(admin, first bool, label string) (token string, e EnrollToken, err error) {
	if admin && first {
		return "", EnrollToken{}, errors.New("admin and first cannot be used together")
	}
	if label != "" {
		if err := ValidateLabel(label); err != nil {
			return "", EnrollToken{}, err
		}
	}
	if first {
		token, e, err = s.Tokens.IssueFirst(label)
	} else {
		token, e, err = s.Tokens.Issue(admin, label)
	}
	if err != nil {
		return "", EnrollToken{}, err
	}
	e.Admin = s.makesAdmin(e)
	s.audit.Write("enroll_token_issued", map[string]any{"admin": e.Admin, "label": label, "expires": e.Expires.UTC().Format(time.RFC3339), "rp_id": s.cfg.RPID})
	return token, e, nil
}

// makesAdmin reports whether a passkey registered now with the token would be an administrator.
func (s *Service) makesAdmin(e EnrollToken) bool { return e.Admin || e.First && s.Store.Count() == 0 }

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

// ---- Ceremonies (begin to finish) ----

// maxCeremony is the upper limit of a sealed ceremony accepted back from the client.
const maxCeremony = 8 << 10

// putCeremony seals the ceremony state into an opaque string for the client (nothing is stored on the server).
func (s *Service) putCeremony(c *ceremony) (string, error) {
	c.Expires = s.now().Add(ceremonyTTL)
	plain, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, s.sealKey.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := s.sealKey.Seal(nonce, nonce, plain, []byte(c.Kind))
	return base64.RawURLEncoding.EncodeToString(sealed), nil
}

// openCeremony opens a sealed ceremony of the given kind. It returns nil if the value was not issued by this
// gateway (since it started), is of another kind, has expired, or its challenge was already used successfully.
func (s *Service) openCeremony(id, kind string) *ceremony {
	if len(id) > maxCeremony {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(id)
	ns := s.sealKey.NonceSize()
	if err != nil || len(raw) < ns {
		return nil
	}
	plain, err := s.sealKey.Open(nil, raw[:ns], raw[ns:], []byte(kind))
	if err != nil {
		return nil
	}
	var c ceremony
	if json.Unmarshal(plain, &c) != nil || c.Kind != kind || c.Data == nil || !s.now().Before(c.Expires) {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.used[c.Data.Challenge]; ok {
		return nil
	}
	return &c
}

// markUsed records that the ceremony completed successfully, so that it cannot be completed again. Only successful
// ceremonies are recorded (each needs a valid passkey), so the set stays small; entries are dropped after they expire.
func (s *Service) markUsed(c *ceremony) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, exp := range s.used {
		if now.After(exp) {
			delete(s.used, k)
		}
	}
	if _, ok := s.used[c.Data.Challenge]; ok {
		return false
	}
	s.used[c.Data.Challenge] = c.Expires
	return true
}

// ---- Recording failures ----

// sourceKey returns the unit by which failures are counted (Config.PerSourceLimit).
func (s *Service) sourceKey(r *http.Request) string {
	if !s.cfg.PerSourceLimit {
		return GlobalKey
	}
	return SourceKey(r.RemoteAddr, s.cfg.VPN)
}

// fail records a failed enrollment or login and answers it.
//
// Failures are counted (per source IP with a direct TLS listener, otherwise in one shared counter, because every
// source appears as 127.0.0.1). The lockout only applies to failing attempts: a request that presents a valid
// enrollment token or passkey always succeeds, so nobody can lock the owner out by sending failures. While locked,
// failures are answered with 429 and Retry-After instead of 403. Guessing is not a practical attack either way
// (tokens are 256-bit random values and logins need a passkey signature); the counter mainly makes repeated
// failures visible in the logs. Failures while locked are not logged one by one, only their number once the lockout is
// over, so that sending them does not fill the logs. Lines about failures are also limited in total (failureLog), for
// failures that come from many sources.
func (s *Service) fail(w http.ResponseWriter, r *http.Request, key, event, reason string, err error) {
	key = s.Limiter.Key(key)
	if ok, wait := s.Limiter.Allowed(key); !ok {
		s.Limiter.Refused(key)
		sec := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", fmt.Sprint(sec))
		writeErr(w, http.StatusTooManyRequests, "locked", fmt.Sprintf("Too many failures; try again in %d seconds", sec))
		return
	}
	locked := s.Limiter.Fail(key)
	fields := map[string]any{"reason": reason, "source": key, "remote": r.RemoteAddr}
	if s.failures.allow(key, 1) {
		s.audit.Write(event, fields)
		s.log.Warn("authentication failed", "event", event, "reason", reason, "source", key, "err", err)
	}
	if locked {
		if s.failures.allow(key, 0) {
			s.audit.Write("lockout", map[string]any{"source": key, "seconds": int(LockoutPeriod.Seconds())})
			s.log.Warn("repeated authentication failures; failing attempts are now refused", "source", key, "period", LockoutPeriod)
		}
		time.AfterFunc(LockoutPeriod, func() { s.reportRefused(key) })
	}
	writeErr(w, http.StatusForbidden, "auth_failed", "Authentication failed")
}

// reportRefused records how many failures there were during the lockout that has ended.
func (s *Service) reportRefused(key string) {
	if n := s.Limiter.TakeRefused(key); n > 0 && s.failures.allow(key, n) {
		s.audit.Write("lockout_ended", map[string]any{"source": key, "refused": n})
		s.log.Warn("failing attempts were refused during the lockout", "source", key, "count", n)
	}
}

// setCookie sets (or with maxAge < 0 clears) the session cookie. The __Host- name is used when the cookie can be
// Secure; when clearing, both names are cleared.
func (s *Service) setCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	secure := s.SecureCookie(r)
	name := CookieName
	if secure {
		name = SecureCookieName
	}
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: secure})
	if maxAge < 0 && secure {
		http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
			SameSite: http.SameSiteStrictMode, Secure: true})
	}
}

func (s *Service) startSession(w http.ResponseWriter, r *http.Request, credID []byte, admin bool) (Session, error) {
	// Replace any existing session (prevents session fixation)
	if v := sessionCookie(r); v != "" {
		s.Sessions.Revoke(v)
	}
	// post() has checked that Origin is an allowed Origin
	ss, err := s.Sessions.NewFor(credID, admin, r.Header.Get("Origin"))
	if err != nil {
		return Session{}, err
	}
	// The passkey may have been deleted since it was checked. Deleting removes it from the store before revoking its
	// sessions, so a session made in between is either revoked there or found here
	if _, ok := s.Store.Get(credID); !ok {
		s.Sessions.Revoke(ss.ID)
		return Session{}, ErrNotFound
	}
	s.setCookie(w, r, ss.ID, int(SessionTTL.Seconds()))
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
	if s.cfg.Selftest {
		res["selftest"] = true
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
	id, err := s.putCeremony(&ceremony{Kind: "register", Data: data, Token: req.Token})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot begin registration")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts, "label": tok.Label, "admin": s.makesAdmin(tok)})
}

type finishReq struct {
	Ceremony   string          `json:"ceremony"`
	Credential json.RawMessage `json:"credential"`
}

func (s *Service) handleRegisterFinish(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	var req finishReq
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	c := s.openCeremony(req.Ceremony, "register")
	if c == nil {
		s.fail(w, r, key, "register_failure", "unknown_ceremony", nil)
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(req.Credential)
	if err != nil {
		s.fail(w, r, key, "register_failure", "parse", err)
		return
	}
	cred, err := s.wa.CreateCredential(s.owner(), *c.Data, parsed)
	if err != nil {
		s.fail(w, r, key, "register_failure", "verify", err)
		return
	}
	if !s.markUsed(c) {
		s.fail(w, r, key, "register_failure", "ceremony_reused", nil)
		return
	}
	// Consume the token only after verification (of concurrent enrollments with the same token, only one succeeds)
	tok, ok := s.Tokens.Consume(c.Token)
	if !ok {
		s.fail(w, r, key, "register_failure", "token_expired_or_used", nil)
		return
	}
	label := tok.Label
	if label == "" {
		label = "Passkey " + s.now().Format("2006-01-02 15:04")
	}
	admin, err := s.Store.add(Record{Credential: *cred, Label: label, Admin: tok.Admin}, tok.First)
	if err != nil {
		s.log.Error("cannot save credential", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot save the credential")
		return
	}
	s.Limiter.Success(key)
	ss, err := s.startSession(w, r, cred.ID, admin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot create a session")
		return
	}
	s.audit.Write("register_success", map[string]any{
		"credential": EncodeID(cred.ID), "label": label, "admin": admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("passkey registered", "label", label, "admin", admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "admin": admin, "label": label, "binding": ss.Binding})
}

func (s *Service) handleLoginBegin(w http.ResponseWriter, r *http.Request, body []byte) {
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
	id, err := s.putCeremony(&ceremony{Kind: "login", Data: data})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot begin login")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts})
}

func (s *Service) handleLoginFinish(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	var req finishReq
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "Cannot parse the request")
		return
	}
	c := s.openCeremony(req.Ceremony, "login")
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
	}, *c.Data, parsed)
	if err != nil {
		s.fail(w, r, key, "login_failure", "verify", err)
		return
	}
	if !s.markUsed(c) {
		s.fail(w, r, key, "login_failure", "ceremony_reused", nil)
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
	if errors.Is(err, ErrNotFound) {
		s.fail(w, r, key, "login_failure", "unknown_credential", nil)
		return
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "Cannot create a session")
		return
	}
	s.audit.Write("login_success", map[string]any{
		"credential": rec.ID(), "label": rec.Label, "admin": rec.Admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("logged in", "label", rec.Label, "admin", rec.Admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "admin": rec.Admin, "label": rec.Label, "binding": ss.Binding})
}

func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request, _ []byte) {
	// The session is revoked only with its binding (a cookie that leaked to another server cannot log the owner out);
	// the cookie is cleared in any case
	if ss, ok := s.SessionFromRequest(r); ok && s.Sessions.Revoke(ss.ID) {
		s.audit.Write("logout", map[string]any{"session": audit.Ref(ss.ID), "remote": r.RemoteAddr})
	}
	s.setCookie(w, r, "", -1)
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
	if s.OnDelete != nil {
		s.OnDelete(id)
	}
	s.audit.Write("admin_delete", map[string]any{"session": audit.Ref(ss.ID), "credential": req.ID, "label": rec.Label, "admin": rec.Admin, "revoked_sessions": n})
	s.log.Info("passkey deleted", "label", rec.Label)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked_sessions": n})
}
