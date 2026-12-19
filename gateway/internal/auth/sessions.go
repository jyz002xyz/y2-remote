package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
)

// Session lifetimes
const (
	SessionTTL       = 12 * time.Hour   // absolute lifetime from issuance
	SessionIdle      = 30 * time.Minute // expires after this much inactivity
	AdminReauthLimit = 5 * time.Minute  // admin operations require authenticating with an admin credential within this window
)

// Session is a login session managed on the server side.
type Session struct {
	ID       string // cookie value (base64url of 32 random bytes)
	CredID   []byte // credential used to log in
	Admin    bool   // whether the login used an admin credential
	Created  time.Time
	LastSeen time.Time
	AuthAt   time.Time // time of the (WebAuthn) authentication
}

// Sessions manages issuing and revoking sessions. Map keys are the SHA-256 of the ID.
type Sessions struct {
	mu  sync.Mutex
	m   map[[32]byte]*Session
	now func() time.Time

	// OnRevoke receives the ID of a session that was revoked (logout, credential deletion, expiry). Called outside the lock.
	OnRevoke func(id string)
}

// NewSessions creates an empty session set.
func NewSessions() *Sessions {
	return &Sessions{m: map[[32]byte]*Session{}, now: time.Now}
}

func key(id string) [32]byte { return sha256.Sum256([]byte(id)) }

// New issues a new session after a successful authentication.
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

// Get returns a valid session and updates its last-used time (extending the idle deadline).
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

// Revoke revokes a session.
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

// RevokeCredential revokes every session that logged in with the credential (used when the credential is deleted).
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

// AdminFresh reports whether admin operations may be allowed (an admin credential authenticated within AdminReauthLimit).
func (s *Sessions) AdminFresh(ss Session) bool {
	return ss.Admin && s.now().Sub(ss.AuthAt) <= AdminReauthLimit
}
