// Package auth は WebAuthn（パスキー）による認証、資格情報ストア、登録トークン、セッション、
// 失敗回数制限を担う。HTTP の API は /api/ 以下（docs/ARCHITECTURE.md）。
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

// CookieName はセッション Cookie の名前。
const CookieName = "y2_session"

// ceremonyTTL は登録・ログインの開始から完了までの猶予。
const ceremonyTTL = 5 * time.Minute

// maxCeremonies は同時に進行中の儀式（begin 済みで finish 前）の上限。
const maxCeremonies = 64

const maxBody = 64 << 10

// Config は認証の設定。
type Config struct {
	RPID    string
	RPName  string
	Origins []string // AllowedOrigins で決めた許可 Origin（完全一致で比較する）
	// SessionExtra は、ログインしたクライアントにだけ /api/session で知らせるもの（ホストのキー配列、端末の既定値、確定待ち）
	SessionExtra func(admin bool) map[string]any

	// PerSourceLimit が true なら、失敗回数を送信元 IP ごとに数える（直接 TLS 待ち受け）。
	// false なら全体共通のカウンタにする（serve 構成。送信元がすべて 127.0.0.1 に見えるため）
	PerSourceLimit bool
}

// Service は認証 API と状態を持つ。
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
	token   string // register のみ
	key     string // 失敗回数のキー
	expires time.Time
}

// owner は WebAuthn の利用者（固定の所有者 1 人）。
type owner struct {
	id    []byte
	creds []webauthn.Credential
}

func (o *owner) WebAuthnID() []byte                         { return o.id }
func (o *owner) WebAuthnName() string                       { return "owner" }
func (o *owner) WebAuthnDisplayName() string                { return "y2-remote 所有者" }
func (o *owner) WebAuthnCredentials() []webauthn.Credential { return o.creds }

// NewService は WebAuthn の設定（userVerification=required、residentKey=required、attestation=none）で Service を作る。
func NewService(cfg Config, store *Store, al *audit.Log, log *slog.Logger) (*Service, error) {
	if len(cfg.Origins) == 0 {
		return nil, errors.New("許可 Origin がありません")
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
		return nil, fmt.Errorf("WebAuthn の設定: %w", err)
	}
	return &Service{
		cfg: cfg, wa: wa, Store: store, Tokens: NewTokens(), Sessions: NewSessions(), Limiter: NewLimiter(),
		audit: al, log: log, now: time.Now, ceremonies: map[string]*ceremony{},
	}, nil
}

// Origins は許可 Origin を返す。
func (s *Service) Origins() []string { return slices.Clone(s.cfg.Origins) }

// OriginAllowed は Origin ヘッダが許可 Origin と完全一致するかを返す。
func (s *Service) OriginAllowed(origin string) bool {
	return origin != "" && slices.Contains(s.cfg.Origins, origin)
}

// SecureCookie は Set-Cookie に Secure を付けるかを返す。
// ゲートウェイ自身が TLS で受けた場合と、https の許可 Origin（serve 構成。TLS は tailscale serve が終端）からの要求の場合に付ける。
func (s *Service) SecureCookie(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	o := r.Header.Get("Origin")
	return strings.HasPrefix(o, "https://") && s.OriginAllowed(o)
}

// SessionFromRequest は Cookie から有効なセッションを返す（最終利用時刻も更新する）。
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

// EnrollURLs は登録用 URL（許可 Origin ごと）を返す。トークンはサーバーのログに残らないよう URL のフラグメントに入れる。
func (s *Service) EnrollURLs(token string) []string {
	out := make([]string, len(s.cfg.Origins))
	for i, o := range s.cfg.Origins {
		out[i] = o + "/enroll#token=" + token
	}
	return out
}

// IssueEnroll は登録トークンを発行する（管理用ソケットから呼ばれる）。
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

// Register は /api/ 以下のハンドラを登録する。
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

// Post は、状態を変える API の共通検査（post）を、ほかのパッケージの API に付ける。
func (s *Service) Post(h func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return s.post(h)
}

// post は状態を変える API の共通検査（Origin の完全一致・JSON・大きさ）を行う。
// SameSite=Strict の Cookie に加え、Origin の検査で CSRF を防ぐ。
func (s *Service) post(h func(http.ResponseWriter, *http.Request, []byte)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.OriginAllowed(r.Header.Get("Origin")) {
			writeErr(w, http.StatusForbidden, "forbidden_origin", "許可されていない Origin です")
			return
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			writeErr(w, http.StatusUnsupportedMediaType, "bad_content_type", "JSON で送ってください")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, "too_large", "要求が大きすぎます")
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
		return errors.New("余分なデータがあります")
	}
	return nil
}

// ---- 儀式（begin〜finish）の保持 ----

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
		return "", errors.New("進行中の認証が多すぎます")
	}
	s.ceremonies[id] = c
	return id, nil
}

// takeCeremony は儀式を取り出して消す（1 回限り）。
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

// ---- 失敗の記録 ----

// sourceKey は失敗回数を数える単位を返す（Config.PerSourceLimit）。
func (s *Service) sourceKey(r *http.Request) string {
	if !s.cfg.PerSourceLimit {
		return GlobalKey
	}
	return SourceKey(r.RemoteAddr)
}

func (s *Service) checkLocked(w http.ResponseWriter, key string) bool {
	if ok, wait := s.Limiter.Allowed(key); !ok {
		w.Header().Set("Retry-After", fmt.Sprint(int(wait.Seconds())+1))
		writeErr(w, http.StatusTooManyRequests, "locked", fmt.Sprintf("失敗が続いたため %d 秒間受け付けません", int(wait.Seconds())+1))
		return true
	}
	return false
}

func (s *Service) fail(w http.ResponseWriter, r *http.Request, key, event, reason string, err error) {
	locked := s.Limiter.Fail(key)
	fields := map[string]any{"reason": reason, "source": key, "remote": r.RemoteAddr}
	s.audit.Write(event, fields)
	s.log.Warn("認証に失敗", "event", event, "reason", reason, "source", key, "err", err)
	if locked {
		s.audit.Write("lockout", map[string]any{"source": key, "seconds": int(LockoutPeriod.Seconds())})
		s.log.Warn("失敗が続いたためロックしました", "source", key, "period", LockoutPeriod)
	}
	writeErr(w, http.StatusForbidden, "auth_failed", "認証に失敗しました")
}

func (s *Service) startSession(w http.ResponseWriter, r *http.Request, credID []byte, admin bool) (Session, error) {
	// 既存のセッションは置き換える（セッション固定化を防ぐ）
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

// ---- ハンドラ ----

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
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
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
		s.log.Error("登録を開始できません", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "登録を開始できません")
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
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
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
	// 検証が済んでからトークンを消費する（同じトークンでの並行登録は片方だけが成功する）
	tok, ok := s.Tokens.Consume(c.token)
	if !ok {
		s.fail(w, r, key, "register_failure", "token_expired_or_used", nil)
		return
	}
	label := tok.Label
	if label == "" {
		label = "パスキー " + s.now().Format("2006-01-02 15:04")
	}
	if err := s.Store.Add(Record{Credential: *cred, Label: label, Admin: tok.Admin}); err != nil {
		s.log.Error("資格情報を保存できません", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "資格情報を保存できません")
		return
	}
	s.Limiter.Success(key)
	ss, err := s.startSession(w, r, cred.ID, tok.Admin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "セッションを作れません")
		return
	}
	s.audit.Write("register_success", map[string]any{
		"credential": EncodeID(cred.ID), "label": label, "admin": tok.Admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("パスキーを登録しました", "label", label, "admin", tok.Admin)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "admin": tok.Admin, "label": label})
}

func (s *Service) handleLoginBegin(w http.ResponseWriter, r *http.Request, body []byte) {
	key := s.sourceKey(r)
	if s.checkLocked(w, key) {
		return
	}
	var req struct{}
	if err := strictJSON(body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
		return
	}
	opts, data, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		s.log.Error("ログインを開始できません", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal", "ログインを開始できません")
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
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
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
			return nil, errors.New("未知の user handle")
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
		s.log.Error("資格情報を更新できません", "err", err)
	}
	if regressed {
		// 同期パスキーはカウンタが 0 のままのことがあるため拒否しない
		s.log.Warn("署名カウンタが後退しました（警告のみ）", "label", rec.Label, "stored", rec.Credential.Authenticator.SignCount, "got", cred.Authenticator.SignCount)
		s.audit.Write("sign_count_regressed", map[string]any{"credential": rec.ID(), "label": rec.Label,
			"stored": rec.Credential.Authenticator.SignCount, "got": cred.Authenticator.SignCount})
	}
	s.Limiter.Success(key)
	ss, err := s.startSession(w, r, cred.ID, rec.Admin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "セッションを作れません")
		return
	}
	s.audit.Write("login_success", map[string]any{
		"credential": rec.ID(), "label": rec.Label, "admin": rec.Admin,
		"session": audit.Ref(ss.ID), "source": key, "remote": r.RemoteAddr,
	})
	s.log.Info("ログインしました", "label", rec.Label, "admin", rec.Admin)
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

// requireFreshAdmin は管理操作の前提（直前 5 分以内に管理者資格情報で認証したセッション）を確認する。
func (s *Service) requireFreshAdmin(w http.ResponseWriter, r *http.Request) (Session, bool) {
	ss, ok := s.SessionFromRequest(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthenticated", "ログインしてください")
		return Session{}, false
	}
	if !ss.Admin {
		writeErr(w, http.StatusForbidden, "not_admin", "管理者のパスキーでログインしてください")
		return Session{}, false
	}
	if !s.Sessions.AdminFresh(ss) {
		writeErr(w, http.StatusForbidden, "reauth_required", "管理操作の前に再認証してください（5 分以内）")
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
		return nil, errors.New("資格情報 ID が不正です")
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
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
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
		writeErr(w, http.StatusBadRequest, "bad_request", "要求を解釈できません")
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
		writeErr(w, http.StatusInternalServerError, "internal", "削除できません")
		return
	}
	n := s.Sessions.RevokeCredential(id)
	s.audit.Write("admin_delete", map[string]any{"session": audit.Ref(ss.ID), "credential": req.ID, "label": rec.Label, "admin": rec.Admin, "revoked_sessions": n})
	s.log.Info("パスキーを削除しました", "label", rec.Label)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "revoked_sessions": n})
}
