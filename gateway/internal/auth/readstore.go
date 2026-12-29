package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
)

// StoreView is the contents of a credential file, for a process that only reads it.
type StoreView struct {
	UserID  []byte
	Records []Record
}

// ReadStore reads dir/<rpID>.json without creating or changing anything in it.
func ReadStore(dir, rpID string) (StoreView, error) {
	if err := ValidateRPID(rpID); err != nil {
		return StoreView{}, err
	}
	p := filepath.Join(dir, rpID+".json")
	if err := fsutil.CheckPrivateFile(p); errors.Is(err, os.ErrNotExist) {
		return StoreView{}, nil // no passkey was registered yet
	} else if err != nil {
		return StoreView{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return StoreView{}, err
	}
	var f storeFile
	if err := json.Unmarshal(b, &f); err != nil {
		return StoreView{}, fmt.Errorf("cannot read %s: %w", p, err)
	}
	if f.Version != storeVersion || f.RPID != rpID || len(f.UserID) != 32 {
		return StoreView{}, fmt.Errorf("invalid contents in %s (version=%d rp_id=%q)", p, f.Version, f.RPID)
	}
	return StoreView{UserID: f.UserID, Records: f.Credentials}, nil
}
