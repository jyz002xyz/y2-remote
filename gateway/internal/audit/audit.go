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
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// The file is replaced when it would grow over MaxSize; the one before is kept with OldSuffix.
const (
	MaxSize   = 16 << 20
	OldSuffix = ".1"
)

// Log is the audit log. Write on a nil *Log does nothing (for tests).
type Log struct {
	mu      sync.Mutex
	f       *os.File // nil after a failure to open the next file (tried again with each event)
	size    int64
	maxSize int64
	path    string
	now     func() time.Time
	failing bool // the last write failed (logged once)
	closed  bool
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
	l := &Log{path: path, now: time.Now, maxSize: MaxSize}
	if err := l.openLocked(); err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	return l, nil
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
	if err := l.appendLocked(append(b, '\n')); err != nil {
		if !l.failing {
			slog.Warn("cannot write to the audit log; events are lost until this is solved", "path", l.path, "err", err)
		}
		l.failing = true
		return
	}
	if l.failing {
		slog.Info("the audit log can be written again", "path", l.path)
		l.failing = false
	}
}

func (l *Log) appendLocked(b []byte) error {
	if l.closed {
		return os.ErrClosed
	}
	if err := l.currentLocked(); err != nil {
		return err
	}
	if l.size > 0 && l.size+int64(len(b)) > l.maxSize {
		if err := l.replaceLocked(int64(len(b))); err != nil {
			return err
		}
	}
	_, err := l.f.Write(b)
	return err
}

// currentLocked makes l.f the file that is at the path now, and l.size its size. Another gateway with the same state
// folder may have written to it or replaced it: events written to a file that was replaced twice would be lost.
func (l *Log) currentLocked() error {
	if l.f != nil {
		fi, err := l.f.Stat()
		if at, perr := os.Lstat(l.path); err == nil && perr == nil && os.SameFile(fi, at) {
			l.size = fi.Size()
			return nil
		}
		_ = l.f.Close()
		l.f = nil
	}
	return l.openLocked()
}

// replaceLocked starts a new file if n more bytes do not fit, one gateway at a time.
func (l *Log) replaceLocked(n int64) error {
	// Closed first: Windows does not rename an open file
	_ = l.f.Close()
	l.f = nil
	lock, err := fsutil.Lock(l.path+".lock", true)
	if err != nil {
		return l.openLocked() // another gateway is doing it, or the next event tries again
	}
	defer lock.Close()
	if err := l.openLocked(); err != nil {
		return err
	}
	if l.size+n <= l.maxSize { // another gateway has done it
		return nil
	}
	_ = l.f.Close()
	l.f = nil
	if err := os.Rename(l.path, l.path+OldSuffix); err != nil {
		slog.Warn("cannot start a new audit log file; continuing with the old one", "path", l.path, "err", err)
	}
	return l.openLocked()
}

func (l *Log) openLocked() error {
	// The directory is checked (ours, 0700) and the file is opened with O_NOFOLLOW and checked on the descriptor
	f, err := safefile.OpenAppend(l.path)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	l.f, l.size = f, fi.Size()
	return nil
}

// Close closes the file.
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.f == nil {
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
