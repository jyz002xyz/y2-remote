package grants

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
)

// File holds what passkeys may do beyond the screen, which every passkey may use: <credential directory>/grants/<RP
// ID>.json. It is not part of the credential file, because an older version refuses that file when it finds a field it
// does not know, and nobody could log in after going back to it. An older version does not look at this file.
//
// Only the owner's commands on the host write it (y2-remotectl shell); the gateway never does.
type File struct {
	Version  int                `json:"version"`
	RPID     string             `json:"rp_id"`
	Passkeys map[string]Passkey `json:"passkeys"` // by credential ID (base64url)
}

// Passkey is the entry of one passkey.
type Passkey struct {
	Grants Set `json:"grants"`
}

const fileVersion = 1

// Path returns the path of the file.
func Path(credDir, rpID string) string { return filepath.Join(credDir, "grants", rpID+".json") }

// Load reads the file. Without a file nothing is granted; with one that cannot be read, it is an error.
func Load(credDir, rpID string) (File, error) {
	none := File{Version: fileVersion, RPID: rpID, Passkeys: map[string]Passkey{}}
	p := Path(credDir, rpID)
	if err := fsutil.CheckPrivateFile(p); errors.Is(err, os.ErrNotExist) {
		return none, nil
	} else if err != nil {
		return none, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return none, err
	}
	var f File
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return none, fmt.Errorf("cannot read %s: %w", p, err)
	}
	if f.Version != fileVersion || f.RPID != rpID {
		return none, fmt.Errorf("invalid contents in %s (version=%d rp_id=%q)", p, f.Version, f.RPID)
	}
	if f.Passkeys == nil {
		f.Passkeys = map[string]Passkey{}
	}
	return f, nil
}

// Set gives the grant to the passkey, or takes it away, and writes the file.
func (f *File) Set(credDir, id, grant string, on bool) error {
	if err := Check(Set{grant}); err != nil {
		return err
	}
	g := slices.DeleteFunc(slices.Clone(f.Passkeys[id].Grants), func(n string) bool { return n == grant })
	if on {
		g = append(g, grant)
	}
	if len(g) == 0 {
		delete(f.Passkeys, id)
	} else {
		f.Passkeys[id] = Passkey{Grants: g}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	p := Path(credDir, f.RPID)
	if err := fsutil.EnsurePrivateDir(filepath.Dir(p)); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(p, append(b, '\n'))
}
