package settings

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// 確定待ちの段階
const (
	PhaseApplying = "applying" // 設定ファイルを書き、新しい設定で起動し直すところ
	PhaseTrial    = "trial"    // 新しい設定で待ち受けを始め、確定を待っている
)

// 取り消しの理由
const (
	ReasonRequest     = "request"      // CLI・GUI・クライアントが取り消した
	ReasonTimeout     = "timeout"      // 期限までに確定されなかった
	ReasonStartFailed = "start_failed" // 新しい設定で起動できなかった
	ReasonRecover     = "recover"      // ゲートウェイが動いていないときに y2-remotectl recover で戻した
)

// Pending は確定待ちの状態（settings-pending.json、0600）。
type Pending struct {
	Version int    `json:"version"`
	Phase   string `json:"phase"`
	// File は書き換えた設定ファイル。これと違う設定ファイルで起動したゲートウェイは、この状態に触れない
	File string `json:"file"`
	// Backup は書き換える前の設定ファイルの内容（BackupExisted が偽なら、ファイルはなかった）
	Backup        string              `json:"backup"`
	BackupExisted bool                `json:"backup_existed"`
	Changes       []admin.ValueChange `json:"changes"`
	By            string              `json:"by,omitempty"`
	Created       time.Time           `json:"created"`
	TrialSeconds  int                 `json:"trial_seconds"`
	Deadline      time.Time           `json:"deadline,omitzero"`
}

// StateDir は、確定待ちの状態の置き場所（$XDG_STATE_HOME/y2-remote、既定 ~/.local/state/y2-remote）。
func StateDir() (string, error) {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "y2-remote"), nil
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(h, ".local", "state", "y2-remote"), nil
}

func pendingPath(dir string) string { return filepath.Join(dir, "settings-pending.json") }
func lastPath(dir string) string    { return filepath.Join(dir, "settings-last.json") }

// LoadPending は確定待ちの状態を読む（なければ nil）。
func LoadPending(dir string) (*Pending, error) {
	b, err := os.ReadFile(pendingPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Pending
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	if p.Version != 1 || (p.Phase != PhaseApplying && p.Phase != PhaseTrial) || p.File == "" {
		return nil, errors.New("確定待ちの状態のファイルの内容が不正です")
	}
	return &p, nil
}

func savePending(dir string, p *Pending) error {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return conffile.WriteAtomic(pendingPath(dir), append(b, '\n'))
}

func removePending(dir string) error {
	err := os.Remove(pendingPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// LoadLast は最後の確定・取り消しの結果を読む（なければ nil）。
func LoadLast(dir string) *admin.Last {
	b, err := os.ReadFile(lastPath(dir))
	if err != nil {
		return nil
	}
	var l admin.Last
	if json.Unmarshal(b, &l) != nil {
		return nil
	}
	return &l
}

func saveLast(dir string, l admin.Last) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return conffile.WriteAtomic(lastPath(dir), append(b, '\n'))
}

// restoreFile は、確定待ちの前の設定ファイルの内容に戻す（なかったファイルは消す）。
func restoreFile(p *Pending) error {
	if !p.BackupExisted {
		err := os.Remove(p.File)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return conffile.WriteAtomic(p.File, []byte(p.Backup))
}

// Recover は、ゲートウェイが動いていないときに、確定待ちの前の設定ファイルに戻す（y2-remotectl recover）。
// 戻した Pending を返す（確定待ちがなければ nil）。
func Recover(dir string, now time.Time) (*Pending, error) {
	p, err := LoadPending(dir)
	if err != nil || p == nil {
		return nil, err
	}
	if err := restoreFile(p); err != nil {
		return nil, err
	}
	if err := removePending(dir); err != nil {
		return nil, err
	}
	_ = saveLast(dir, admin.Last{Result: "reverted", Reason: ReasonRecover, By: "y2-remotectl", At: now})
	return p, nil
}
