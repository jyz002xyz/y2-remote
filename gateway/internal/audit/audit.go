// Package audit は監査ログ（JSON Lines、0600、追記のみ）を書く。
// 記録する出来事：登録・ログイン成功/失敗・管理操作・接続置き換え・release_all・DTLS フィンガープリントなど。
// セッション ID やトークンそのものは書かない（ハッシュの先頭だけを書く）。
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
)

// Log は監査ログ。nil の *Log に対する Write は何もしない（テスト用）。
type Log struct {
	mu   sync.Mutex
	f    *os.File
	path string
	now  func() time.Time
}

// DefaultPath は $XDG_STATE_HOME/y2-remote/audit.log（未設定なら ~/.local/state/y2-remote/audit.log）を返す。
func DefaultPath() (string, error) {
	d, err := fsutil.StateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "audit.log"), nil
}

// Open は path を追記用に開く。ディレクトリは 0700、ファイルは 0600。
func Open(path string) (*Log, error) {
	if err := fsutil.EnsurePrivateDir(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("監査ログのディレクトリ: %w", err)
	}
	if err := fsutil.CheckPrivateFile(path); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("監査ログ: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	return &Log{f: f, path: path, now: time.Now}, nil
}

// Path は監査ログのパスを返す。
func (l *Log) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Write は 1 行の JSON を追記する。fields の "time" と "event" は上書きされる。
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

// Close はファイルを閉じる。
func (l *Log) Close() error {
	if l == nil {
		return nil
	}
	return l.f.Close()
}

// Ref は秘密の値（セッション ID など）を監査ログに書くための参照（SHA-256 の先頭 16 桁）を返す。
func Ref(secret string) string {
	if secret == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:8])
}
