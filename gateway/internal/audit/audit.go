// Package audit writes the audit log (JSON Lines, 0600, append-only).
// Recorded events: registration, login success/failure, admin operations, connection replacement, release_all,
// DTLS fingerprints, and so on.
// Session IDs and tokens themselves are never written (only the first part of their hash).
package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// Log is the audit log. Write on a nil *Log does nothing (for tests).
type Log struct {
	mu   sync.Mutex
	f    *os.File
	path string
	now  func() time.Time
}

// DefaultPath returns $XDG_STATE_HOME/y2-remote/audit.log (~/.local/state/y2-remote/audit.log if unset).
func DefaultPath() (string, error) {
	d, err := fsutil.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "audit.log"), nil
}

// Open opens path for appending. The directory is 0700 and the file is 0600.
func Open(path string) (*Log, error) {
	// The directory is checked (ours, 0700) and the file is opened with O_NOFOLLOW and checked on the descriptor
	f, err := safefile.OpenAppend(path)
	if err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	return &Log{f: f, path: path, now: time.Now}, nil
}

// Path returns the path of the audit log.
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Write appends one line of JSON. "time" and "event" in fields are overwritten.
func (l *Log) Write(event string, fields map[string]any) {
	if l == nil {
		return
	}
	rec := make(map[string]any, len(fields)+2)
	for k, v := range fields {
		rec[k] = v
	}
	rec["time"] = l.now().UTC().Format(time.RFC3339Nano)
	rec["event"] = event
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.f.Write(append(b, '\n'))
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	return l.f.Close()
}

// Ref returns a reference (the first 16 hex digits of SHA-256) for writing a secret value (such as a session ID)
// to the audit log.
func Ref(secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}
