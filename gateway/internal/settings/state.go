package settings

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// Phases of a pending change
const (
	PhaseApplying = "applying" // writing the settings file and restarting with the new settings
	PhaseTrial    = "trial"    // listening with the new settings and waiting for confirmation
)

// Revert reasons
const (
	ReasonRequest     = "request"      // reverted by the CLI, GUI or a client
	ReasonTimeout     = "timeout"      // not confirmed before the deadline
	ReasonStartFailed = "start_failed" // could not start with the new settings
	ReasonRecover     = "recover"      // reverted with y2-remotectl recover while the gateway was not running
	ReasonStart       = "start"        // not a revert: found when starting that the file was edited (ResultEdited)
	ReasonUnfinished  = "unfinished"   // the file had been restored, but not everything was done before the gateway ended
)

// ResultEdited is the Result of admin.Last when a change was not reverted because the file was edited after it.
const ResultEdited = "edited"

// Pending is the state of a change awaiting confirmation (settings-pending.json, 0600).
type Pending struct {
	Version int    `json:"version"`
	Phase   string `json:"phase"`
	// File is the settings file that was rewritten. A gateway started with a different settings file does not touch this state
	File string `json:"file"`
	// Backup is the settings file's content before the rewrite (if BackupExisted is false, the file did not exist)
	Backup        string `json:"backup"`
	BackupExisted bool   `json:"backup_existed"`
	// Written is the SHA-256 (hex) of the content that the change wrote. A file that is something else by now was edited
	// since, and is not overwritten. Empty in the state of versions that did not record it
	Written      string              `json:"written,omitempty"`
	Changes      []admin.ValueChange `json:"changes"`
	By           string              `json:"by,omitempty"`
	Created      time.Time           `json:"created"`
	TrialSeconds int                 `json:"trial_seconds"`
	Deadline     time.Time           `json:"deadline,omitzero"`
}

// StateDir returns where the pending state is kept ($XDG_STATE_HOME/y2-remote, default ~/.local/state/y2-remote;
// on macOS and Windows see ipc.DefaultStateDir).
func StateDir() (string, error) {
	ipc.GuardDefaultPath("state directory")
	if d := os.Getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "y2-remote"), nil
	}
	return ipc.DefaultStateDir()
}

func pendingPath(dir string) string { return filepath.Join(dir, "settings-pending.json") }
func lastPath(dir string) string    { return filepath.Join(dir, "settings-last.json") }

// LoadPending reads the pending state (nil if there is none). The file must be a regular file owned by us (not a
// symbolic link), since its File and Backup decide which file a revert rewrites.
func LoadPending(dir string) (*Pending, error) {
	b, err := safefile.ReadFile(pendingPath(dir))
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
		return nil, errors.New("invalid contents in the pending state file")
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

// LoadLast reads the result of the last confirmation or revert (nil if there is none).
func LoadLast(dir string) *admin.Last {
	b, err := safefile.ReadFile(lastPath(dir))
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

func digest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// checkUnedited returns ErrEdited if the settings file holds neither what the pending change wrote nor what was there
// before it. A file that is gone has nothing to lose.
func checkUnedited(p *Pending) error {
	if p.Written == "" {
		return nil
	}
	b, exists, err := readFile(p.File)
	if err != nil {
		return err
	}
	if !exists || digest(b) == p.Written || (p.BackupExisted && string(b) == p.Backup) {
		return nil
	}
	return ErrEdited
}

// restored tells whether the settings file is as it was before the pending change.
func restored(p *Pending) bool {
	b, exists, err := readFile(p.File)
	return err == nil && exists == p.BackupExisted && string(b) == p.Backup
}

// restoreFile restores the settings file to its content before the pending change (deletes it if it did not exist).
// It leaves a file alone that was edited since (ErrEdited).
func restoreFile(p *Pending) error {
	if err := checkUnedited(p); err != nil {
		return err
	}
	if !p.BackupExisted {
		err := os.Remove(p.File)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return conffile.WriteAtomic(p.File, []byte(p.Backup))
}

// Errors of Recover
var (
	ErrInUse     = errors.New("a gateway is running with this state directory")
	ErrOtherFile = errors.New("the pending change is to another configuration file")
	// ErrEdited: also returned by Revert. The change is no longer pending then
	ErrEdited = server.ErrEdited
)

func lockPath(dir string) string { return filepath.Join(dir, "gateway.lock") }

// Hold marks the state directory as used by a running gateway, until the returned file is closed or the process ends.
// Several gateways may hold it at once; it only keeps Recover away.
func Hold(dir string) (io.Closer, error) {
	if err := fsutil.EnsurePrivateDir(dir); err != nil {
		return nil, err
	}
	return fsutil.Lock(lockPath(dir), false)
}

// Recover restores the settings file from before the pending change while the gateway is not running
// (y2-remotectl recover). It returns the reverted Pending (nil if nothing was pending). file is the settings file the
// gateway uses: a pending change to another file is refused (ErrOtherFile), and so is everything while a gateway holds
// the state directory (ErrInUse).
func Recover(dir, file string, now time.Time) (*Pending, error) {
	p, err := LoadPending(dir)
	if err != nil || p == nil {
		return nil, err
	}
	l, err := fsutil.Lock(lockPath(dir), true)
	if errors.Is(err, fsutil.ErrLocked) {
		return nil, ErrInUse
	}
	if err != nil {
		return nil, err
	}
	defer l.Close()
	// Read again: it may have been settled before the lock was taken
	if p, err = LoadPending(dir); err != nil || p == nil {
		return nil, err
	}
	if filepath.Clean(p.File) != filepath.Clean(file) {
		return nil, fmt.Errorf("%w: %s", ErrOtherFile, p.File)
	}
	if err := restoreFile(p); errors.Is(err, ErrEdited) {
		if err := removePending(dir); err != nil {
			return nil, err
		}
		_ = saveLast(dir, admin.Last{Result: ResultEdited, Reason: ReasonRecover, By: "y2-remotectl", At: now})
		return nil, err
	} else if err != nil {
		return nil, err
	}
	if err := removePending(dir); err != nil {
		return nil, err
	}
	_ = saveLast(dir, admin.Last{Result: "reverted", Reason: ReasonRecover, By: "y2-remotectl", At: now})
	return p, nil
}
