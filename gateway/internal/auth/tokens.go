package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"sync"
	"time"
)

// EnrollTokenTTL は登録トークンの有効期限。
const EnrollTokenTTL = 10 * time.Minute

// maxTokens は同時に有効な登録トークンの上限（古いものから捨てる）。
const maxTokens = 16

// EnrollToken は登録トークンの属性。
type EnrollToken struct {
	Admin   bool
	Label   string
	Expires time.Time
	hash    [32]byte
}

// Tokens は 1 回限りの登録トークン。メモリにだけ持ち（ゲートウェイを再起動すると無効になる）、
// トークンそのものではなく SHA-256 を保持する。照合は全件を定数時間で比較する。
type Tokens struct {
	mu   sync.Mutex
	list []*EnrollToken
	now  func() time.Time
}

// NewTokens は空のトークン集合を作る。
func NewTokens() *Tokens { return &Tokens{now: time.Now} }

// Issue は 32 バイト乱数のトークンを発行する。
func (t *Tokens) Issue(admin bool, label string) (string, EnrollToken, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", EnrollToken{}, err
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	e := &EnrollToken{Admin: admin, Label: label, Expires: t.now().Add(EnrollTokenTTL), hash: sha256.Sum256([]byte(tok))}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pruneLocked()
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
		if now.Before(e.Expires) {
			kept = append(kept, e)
		}
	}
	clear(t.list[len(kept):])
	t.list = kept
}

// find は有効なトークンを探す。全件を定数時間比較し、途中で打ち切らない。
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

// Lookup は有効なトークンの属性を返す（消費しない）。登録の開始時に使う。
func (t *Tokens) Lookup(tok string) (EnrollToken, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i := t.findLocked(tok); i >= 0 {
		return *t.list[i], true
	}
	return EnrollToken{}, false
}

// Consume は有効なトークンを消費（破棄）して属性を返す。登録の完了時に使う。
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
