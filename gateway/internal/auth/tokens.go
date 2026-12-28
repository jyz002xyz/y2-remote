package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"slices"
	"sync"
	"time"
)

// EnrollTokenTTL is the lifetime of an enrollment token.
const EnrollTokenTTL = 10 * time.Minute

// maxTokens is the maximum number of simultaneously valid enrollment tokens (the oldest are dropped).
const maxTokens = 16

// EnrollToken holds the attributes of an enrollment token.
type EnrollToken struct {
	Admin   bool
	First   bool // makes an administrator only if no passkey is registered when the enrollment completes
	Label   string
	Expires time.Time
	hash    [32]byte
}

// Tokens holds one-time enrollment tokens. They are kept only in memory (restarting the gateway invalidates them),
// and only their SHA-256 is stored, not the token itself. Lookups compare against every entry in constant time.
type Tokens struct {
	mu   sync.Mutex
	list []*EnrollToken
	now  func() time.Time
}

// NewTokens creates an empty token set.
func NewTokens() *Tokens { return &Tokens{now: time.Now} }

// Issue issues a token of 32 random bytes.
func (t *Tokens) Issue(admin bool, label string) (string, EnrollToken, error) {
	return t.issue(EnrollToken{Admin: admin, Label: label})
}

// IssueFirst issues a token with First set, in place of an earlier one of this kind.
func (t *Tokens) IssueFirst(label string) (string, EnrollToken, error) {
	return t.issue(EnrollToken{First: true, Label: label})
}

func (t *Tokens) issue(n EnrollToken) (string, EnrollToken, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", EnrollToken{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	e := &n
	e.Expires, e.hash = t.now().Add(EnrollTokenTTL), sha256.Sum256([]byte(tok))
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked()
	if e.First {
		t.list = slices.DeleteFunc(t.list, func(o *EnrollToken) bool { return o.First })
	}
	if len(t.list) >= maxTokens {
		t.list = t.list[1:]
	}
	t.list = append(t.list, e)
	return tok, *e, nil
}

func (t *Tokens) pruneLocked() {
	now := t.now()
	kept := t.list[:0]
	for _, e := range t.list {
		if !passed(now, e.Expires) {
			kept = append(kept, e)
		}
	}
	clear(t.list[len(kept):])
	t.list = kept
}

// findLocked looks for a valid token. It compares every entry in constant time and never stops early.
func (t *Tokens) findLocked(tok string) int {
	t.pruneLocked()
	h := sha256.Sum256([]byte(tok))
	idx := -1
	for i, e := range t.list {
		if subtle.ConstantTimeCompare(h[:], e.hash[:]) == 1 {
			idx = i
		}
	}
	return idx
}

// Lookup returns the attributes of a valid token without consuming it. Used when enrollment begins.
func (t *Tokens) Lookup(tok string) (EnrollToken, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.findLocked(tok); i >= 0 {
		return *t.list[i], true
	}
	return EnrollToken{}, false
}

// Consume consumes (discards) a valid token and returns its attributes. Used when enrollment completes.
func (t *Tokens) Consume(tok string) (EnrollToken, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := t.findLocked(tok)
	if i < 0 {
		return EnrollToken{}, false
	}
	e := *t.list[i]
	t.list = append(t.list[:i], t.list[i+1:]...)
	return e, true
}
