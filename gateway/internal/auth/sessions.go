package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// セッションの期限
const (
	SessionTTL       = 12 * time.Hour   // 発行からの絶対期限
	SessionIdle      = 30 * time.Minute // 無操作で失効
	AdminReauthLimit = 5 * time.Minute  // 管理操作には、この時間内に管理者資格情報で認証していること
)

// Session はサーバー側で管理するログインセッション。
type Session struct {
	ID       string // Cookie の値（32 バイト乱数の base64url）
	CredID   []byte // ログインに使った資格情報
	Admin    bool   // 管理者資格情報でログインしたか
	Created  time.Time
	LastSeen time.Time
	AuthAt   time.Time // 認証（WebAuthn）を行った時刻
}

// Sessions はセッションの発行・失効を管理する。マップのキーは ID の SHA-256。
type Sessions struct {
	mu  sync.Mutex
	m   map[[32]byte]*Session
	now func() time.Time

	// OnRevoke は失効（ログアウト・資格情報削除・期限切れ）したセッションの ID を受け取る。ロックの外で呼ぶ。
	OnRevoke func(id string)
}

// NewSessions は空のセッション集合を作る。
func NewSessions() *Sessions {
	return &Sessions{m: map[[32]byte]*Session{}, now: time.Now}
}

func key(id string) [32]byte { return sha256.Sum256([]byte(id)) }

// New は認証成功時に新しいセッションを発行する。
func (s *Sessions) New(credID []byte, admin bool) (Session, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, err
	}
	now := s.now()
	ss := &Session{ID: base64.RawURLEncoding.EncodeToString(raw), CredID: bytes.Clone(credID), Admin: admin, Created: now, LastSeen: now, AuthAt: now}
	s.mu.Lock()
	s.m[key(ss.ID)] = ss
	expired := s.pruneLocked()
	s.mu.Unlock()
	s.notify(expired)
	return *ss, nil
}

func (s *Sessions) valid(ss *Session) bool {
	now := s.now()
	return now.Sub(ss.Created) < SessionTTL && now.Sub(ss.LastSeen) < SessionIdle
}

func (s *Sessions) pruneLocked() []string {
	var out []string
	for k, ss := range s.m {
		if !s.valid(ss) {
			delete(s.m, k)
			out = append(out, ss.ID)
		}
	}
	return out
}

func (s *Sessions) notify(ids []string) {
	if s.OnRevoke == nil {
		return
	}
	for _, id := range ids {
		s.OnRevoke(id)
	}
}

// Get は有効なセッションを返し、最終利用時刻を更新する（アイドル期限の延長）。
func (s *Sessions) Get(id string) (Session, bool) {
	if id == "" {
		return Session{}, false
	}
	s.mu.Lock()
	k := key(id)
	ss, ok := s.m[k]
	if ok && !s.valid(ss) {
		delete(s.m, k)
		s.mu.Unlock()
		s.notify([]string{id})
		return Session{}, false
	}
	if !ok {
		s.mu.Unlock()
		return Session{}, false
	}
	ss.LastSeen = s.now()
	out := *ss
	s.mu.Unlock()
	return out, true
}

// Revoke はセッションを失効させる。
func (s *Sessions) Revoke(id string) bool {
	s.mu.Lock()
	k := key(id)
	_, ok := s.m[k]
	delete(s.m, k)
	s.mu.Unlock()
	if ok {
		s.notify([]string{id})
	}
	return ok
}

// RevokeCredential はその資格情報でログインしたセッションをすべて失効させる（資格情報の削除時）。
func (s *Sessions) RevokeCredential(credID []byte) int {
	s.mu.Lock()
	var ids []string
	for k, ss := range s.m {
		if bytes.Equal(ss.CredID, credID) {
			delete(s.m, k)
			ids = append(ids, ss.ID)
		}
	}
	s.mu.Unlock()
	s.notify(ids)
	return len(ids)
}

// AdminFresh は管理操作を許してよいか（管理者資格情報で AdminReauthLimit 以内に認証したか）を返す。
func (s *Sessions) AdminFresh(ss Session) bool {
	return ss.Admin && s.now().Sub(ss.AuthAt) <= AdminReauthLimit
}
