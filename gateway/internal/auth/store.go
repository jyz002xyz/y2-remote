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

// Credential store errors
var (
	ErrNotFound  = errors.New("credential not found")
	ErrLastAdmin = errors.New("the last admin credential cannot be deleted")
	ErrDuplicate = errors.New("the same credential is already registered")
)

// Record is one passkey (credential).
type Record struct {
	Credential webauthn.Credential `json:"credential"`
	Label      string              `json:"label"`
	// Admin is true only for credentials enrolled with a token issued with --admin (it does not depend on the AAGUID).
	Admin      bool      `json:"admin"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
}

// ID returns the base64url (unpadded) form of the credential ID. Used in the API and the audit log.
func (r *Record) ID() string { return EncodeID(r.Credential.ID) }

// EncodeID encodes a credential ID as base64url (unpadded).
func EncodeID(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

const storeVersion = 1

type storeFile struct {
	Version     int      `json:"version"`
	RPID        string   `json:"rp_id"`
	UserID      []byte   `json:"user_id"` // WebAuthn user handle (for the single fixed owner)
	Credentials []Record `json:"credentials"`
}

// Store is the credential file for one RP ID (<dir>/<RP ID>.json).
// Passkeys for different RP IDs are different things, so they are kept in separate files and never mixed.
type Store struct {
	path string
	now  func() time.Time

	mu   sync.Mutex
	data storeFile
}

// DefaultCredentialDir returns $XDG_CONFIG_HOME/y2-remote/credentials (~/.config/y2-remote/credentials if unset).
func DefaultCredentialDir() (string, error) {
	d, err := fsutil.ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "credentials"), nil
}

// OpenStore opens dir/<rpID>.json. If it does not exist, it creates a new owner user handle and saves it.
// The directory is 0700 and the file 0600 (fixed if looser). It is an error if they are not owned by the current user.
func OpenStore(dir, rpID string) (*Store, error) {
	if err := ValidateRPID(rpID); err != nil {
		return nil, err
	}
	if err := fsutil.EnsurePrivateDir(dir); err != nil {
		return nil, fmt.Errorf("credential directory: %w", err)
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
			return nil, fmt.Errorf("cannot read %s: %w", s.path, err)
		}
		if s.data.Version != storeVersion || s.data.RPID != rpID || len(s.data.UserID) != 32 {
			return nil, fmt.Errorf("invalid contents in %s (version=%d rp_id=%q)", s.path, s.data.Version, s.data.RPID)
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

// Path returns the file path.
func (s *Store) Path() string { return s.path }

func (s *Store) saveLocked() error {
	b, err := json.MarshalIndent(&s.data, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(s.path, append(b, '\n'))
}

// UserID returns the owner's user handle.
func (s *Store) UserID() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.data.UserID)
}

// Records returns a copy of all credentials.
func (s *Store) Records() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Record(nil), s.data.Credentials...)
}

// Credentials returns just the credentials, for the WebAuthn library.
func (s *Store) Credentials() []webauthn.Credential {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]webauthn.Credential, len(s.data.Credentials))
	for i := range s.data.Credentials {
		out[i] = s.data.Credentials[i].Credential
	}
	return out
}

// Get returns one record by credential ID.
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

// AdminCount returns the number of admin credentials.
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

// Count returns the number of credentials.
func (s *Store) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.data.Credentials)
}

// Add adds a credential and saves the file.
func (s *Store) Add(r Record) error {
	_, err := s.add(r, false)
	return err
}

// add is Add. With first, the credential becomes an administrator if there is no other one. Returns whether it is one.
func (s *Store) add(r Record, first bool) (admin bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexLocked(r.Credential.ID) >= 0 {
		return false, ErrDuplicate
	}
	r.Admin = r.Admin || first && len(s.data.Credentials) == 0
	if r.CreatedAt.IsZero() {
		r.CreatedAt = s.now()
	}
	prev := s.data.Credentials
	s.data.Credentials = append(append([]Record(nil), prev...), r)
	if err := s.saveLocked(); err != nil {
		s.data.Credentials = prev
		return false, err
	}
	return r.Admin, nil
}

// UpdateAfterLogin saves the credential (signature counter, flags) after a successful login.
// If the signature counter went backwards (CloneWarning), the login is not rejected; the stored counter is not
// lowered and regressed=true is returned (synced passkeys may keep the counter at 0, so this is only a warning).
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

// Rename changes the label.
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

// Delete deletes a credential. The last admin credential cannot be deleted (ErrLastAdmin).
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
