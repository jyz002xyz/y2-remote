package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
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
//
// A session is identified by two secrets: ID travels in the session cookie, and Binding is kept by the client in
// storage that belongs to one Origin (localStorage) and sent with every API request and WebSocket. Cookies are not
// separated by port (and, without TLS, not by scheme), so a cookie alone may reach another server on the same host;
// requiring the binding as well means such a server cannot use the session.
type Session struct {
	ID       string // cookie value (base64url of 32 random bytes)
	Binding  string // second secret (base64url of 32 random bytes); only filled in the value returned by New/NewFor
	Origin   string // Origin the session was issued to ("" when not bound to an Origin)
	CredID   []byte // credential used to log in
	Admin    bool   // whether the login used an admin credential
	Created  time.Time
	LastSeen time.Time
	AuthAt   time.Time // time of the (WebAuthn) authentication

	binding [32]byte // SHA-256 of Binding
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

func randomID() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// New issues a new session that is not bound to an Origin (tests).
func (s *Sessions) New(credID []byte, admin bool) (Session, error) {
	return s.NewFor(credID, admin, "")
}

// NewFor issues a new session after a successful authentication, bound to origin. The returned value is the only
// place where Binding appears in plain text.
func (s *Sessions) NewFor(credID []byte, admin bool, origin string) (Session, error) {
	id, err := randomID()
	if err != nil {
		return Session{}, err
	}
	bind, err := randomID()
	if err != nil {
		return Session{}, err
	}
	now := s.now()
	ss := &Session{ID: id, Origin: origin, CredID: bytes.Clone(credID), Admin: admin, Created: now, LastSeen: now, AuthAt: now,
		binding: sha256.Sum256([]byte(bind))}
	s.mu.Lock()
	s.m[key(ss.ID)] = ss
	expired := s.pruneLocked()
	s.mu.Unlock()
	s.notify(expired)
	out := *ss
	out.Binding = bind
	return out, nil
}

// BindingMatches reports whether binding is the second secret of the session.
func (ss Session) BindingMatches(binding string) bool {
	if binding == "" {
		return false
	}
	h := sha256.Sum256([]byte(binding))
	return subtle.ConstantTimeCompare(h[:], ss.binding[:]) == 1
}

func (s *Sessions) valid(ss *Session) bool {
	now := s.now()
	return since(now, ss.Created) < SessionTTL && since(now, ss.LastSeen) < SessionIdle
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
func (s *Sessions) Get(id string) (Session, bool) { return s.get(id, nil, true) }

// GetBound is Get for a request that must also carry the session's binding. The last-used time is updated only when
// the binding matches, so the cookie alone cannot keep a session alive.
func (s *Sessions) GetBound(id, binding string) (Session, bool) { return s.get(id, &binding, true) }

// Peek returns a valid session without updating its last-used time.
func (s *Sessions) Peek(id string) (Session, bool) { return s.get(id, nil, false) }

func (s *Sessions) get(id string, binding *string, touch bool) (Session, bool) {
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
	if !ok || (binding != nil && !ss.BindingMatches(*binding)) {
		s.mu.Unlock()
		return Session{}, false
	}
	if touch {
		ss.LastSeen = s.now()
	}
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
	return ss.Admin && since(s.now(), ss.AuthAt) <= AdminReauthLimit
}
