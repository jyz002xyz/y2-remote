package auth

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
)

// 資格情報ストアのエラー
var (
	ErrNotFound  = errors.New("資格情報が見つかりません")
	ErrLastAdmin = errors.New("最後の管理者資格情報は削除できません")
	ErrDuplicate = errors.New("同じ資格情報が既に登録されています")
)

// Record は 1 つのパスキー（資格情報）。
type Record struct {
	Credential webauthn.Credential `json:"credential"`
	Label      string              `json:"label"`
	// Admin は --admin で発行した登録トークンで登録したものだけ true（AAGUID には依存しない）。
	Admin      bool      `json:"admin"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// ID は資格情報 ID の base64url（パディングなし）表現を返す。API と監査ログで使う。
func (r *Record) ID() string { return EncodeID(r.Credential.ID) }

// EncodeID は資格情報 ID を base64url（パディングなし）にする。
func EncodeID(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

const storeVersion = 1

type storeFile struct {
	Version     int      `json:"version"`
	RPID        string   `json:"rp_id"`
	UserID      []byte   `json:"user_id"` // WebAuthn の user handle（固定の所有者 1 人分）
	Credentials []Record `json:"credentials"`
}

// Store は RP ID ごとの資格情報ファイル（<dir>/<RP ID>.json）。
// RP ID が違えばパスキーも別物なので、ファイルを分けて混ざらないようにする。
type Store struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	data storeFile
}

// DefaultCredentialDir は $XDG_CONFIG_HOME/y2-remote/credentials（未設定なら ~/.config/y2-remote/credentials）を返す。
func DefaultCredentialDir() (string, error) {
	d, err := fsutil.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "credentials"), nil
}

// OpenStore は dir/<rpID>.json を開く。なければ所有者の user handle を新たに作って保存する。
// ディレクトリは 0700、ファイルは 0600（緩ければ直す）。自分の所有でなければエラー。
func OpenStore(dir, rpID string) (*Store, error) {
	if err := ValidateRPID(rpID); err != nil {
		return nil, err
	}
	if err := fsutil.EnsurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("資格情報のディレクトリ: %w", err)
	}
	s := &Store{path: filepath.Join(dir, rpID+".json"), now: time.Now}
	err := fsutil.CheckPrivateFile(s.path)
	switch {
	case err == nil:
		b, err := os.ReadFile(s.path)
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s.data); err != nil {
			return nil, fmt.Errorf("%s を読めません: %w", s.path, err)
		}
		if s.data.Version != storeVersion || s.data.RPID != rpID || len(s.data.UserID) != 32 {
			return nil, fmt.Errorf("%s の内容が不正です（version=%d rp_id=%q）", s.path, s.data.Version, s.data.RPID)
		}
	case errors.Is(err, os.ErrNotExist):
		uid := make([]byte, 32)
		if _, err := rand.Read(uid); err != nil {
			return nil, err
		}
		s.data = storeFile{Version: storeVersion, RPID: rpID, UserID: uid, Credentials: []Record{}}
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	return s, nil
}

// Path はファイルのパスを返す。
func (s *Store) Path() string { return s.path }

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(&s.data, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.path, append(b, '\n'))
}

// UserID は所有者の user handle を返す。
func (s *Store) UserID() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.data.UserID)
}

// Records は全資格情報の写しを返す。
func (s *Store) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Record(nil), s.data.Credentials...)
}

// Credentials は WebAuthn ライブラリ向けに資格情報だけを返す。
func (s *Store) Credentials() []webauthn.Credential {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]webauthn.Credential, len(s.data.Credentials))
	for i := range s.data.Credentials {
		out[i] = s.data.Credentials[i].Credential
	}
	return out
}

// Get は資格情報 ID で 1 件を返す。
func (s *Store) Get(id []byte) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.indexLocked(id); i >= 0 {
		return s.data.Credentials[i], true
	}
	return Record{}, false
}

func (s *Store) indexLocked(id []byte) int {
	for i := range s.data.Credentials {
		if bytes.Equal(s.data.Credentials[i].Credential.ID, id) {
			return i
		}
	}
	return -1
}

// AdminCount は管理者資格情報の数を返す。
func (s *Store) AdminCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.data.Credentials {
		if r.Admin {
			n++
		}
	}
	return n
}

// Add は資格情報を追加して保存する。
func (s *Store) Add(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexLocked(r.Credential.ID) >= 0 {
		return ErrDuplicate
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	prev := s.data.Credentials
	s.data.Credentials = append(append([]Record(nil), prev...), r)
	if err := s.saveLocked(); err != nil {
		s.data.Credentials = prev
		return err
	}
	return nil
}

// UpdateAfterLogin はログイン成功後の資格情報（署名カウンタ・フラグ）を保存する。
// 署名カウンタが後退していた場合（CloneWarning）は拒否せず、保存済みのカウンタを下げずに regressed=true を返す
// （同期パスキーはカウンタが 0 のままのことがあるため、警告にとどめる）。
func (s *Store) UpdateAfterLogin(c *webauthn.Credential) (regressed bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(c.ID)
	if i < 0 {
		return false, ErrNotFound
	}
	prev := s.data.Credentials[i]
	r := prev
	regressed = c.Authenticator.CloneWarning
	if c.Authenticator.SignCount > r.Credential.Authenticator.SignCount {
		r.Credential.Authenticator.SignCount = c.Authenticator.SignCount
	}
	r.Credential.Flags = c.Flags
	r.LastUsedAt = s.now()
	s.data.Credentials[i] = r
	if err := s.saveLocked(); err != nil {
		s.data.Credentials[i] = prev
		return regressed, err
	}
	return regressed, nil
}

// Rename はラベルを変える。
func (s *Store) Rename(id []byte, label string) error {
	if err := ValidateLabel(label); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	prev := s.data.Credentials[i].Label
	s.data.Credentials[i].Label = label
	if err := s.saveLocked(); err != nil {
		s.data.Credentials[i].Label = prev
		return err
	}
	return nil
}

// Delete は資格情報を削除する。最後の管理者資格情報は削除できない（ErrLastAdmin）。
func (s *Store) Delete(id []byte) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexLocked(id)
	if i < 0 {
		return Record{}, ErrNotFound
	}
	r := s.data.Credentials[i]
	if r.Admin {
		admins := 0
		for _, c := range s.data.Credentials {
			if c.Admin {
				admins++
			}
		}
		if admins <= 1 {
			return Record{}, ErrLastAdmin
		}
	}
	prev := s.data.Credentials
	next := make([]Record, 0, len(prev)-1)
	next = append(next, prev[:i]...)
	s.data.Credentials = append(next, prev[i+1:]...)
	if err := s.saveLocked(); err != nil {
		s.data.Credentials = prev
		return Record{}, err
	}
	return r, nil
}
