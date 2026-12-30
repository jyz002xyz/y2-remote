//go:build windows

package conffile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

// SystemDir is the location of the system configuration: %ProgramData%\y2-remote (C:\ProgramData\y2-remote if the
// variable is missing or not an absolute path).
var SystemDir = systemDir()

func systemDir() string {
	d := os.Getenv("ProgramData")
	if d == "" || !filepath.IsAbs(d) {
		d = `C:\ProgramData`
	}
	return filepath.Join(d, "y2-remote")
}

// trusted reports whether sid may own or write a configuration file: this user, SYSTEM, Administrators or
// TrustedInstaller (the Windows counterparts of "root or this user").
func trusted(sid *windows.SID) bool { return winacl.IsSelf(sid) || winacl.IsAdminLike(sid) }

// trustedIn is trusted for what is in dir. In the system configuration's directory the gateway's service account is
// trusted too: it writes the settings there, and an administrator who runs "gateway check-config" is not that account.
func trustedIn(dir string) func(*windows.SID) bool {
	if !strings.EqualFold(filepath.Clean(dir), filepath.Clean(SystemDir)) {
		return trusted
	}
	svc, err := winacl.ServiceSID(safefile.GatewayServiceName)
	if err != nil {
		return trusted
	}
	return func(sid *windows.SID) bool { return trusted(sid) || sid != nil && sid.Equals(svc) }
}

// checkFileSecurity refuses a configuration file that is owned by an untrusted account or whose DACL lets any other
// account write it.
func checkFileSecurity(f *os.File, path string, _ os.FileInfo) error {
	sec, err := winacl.OfHandle(windows.Handle(f.Fd()))
	if err != nil {
		return fmt.Errorf("config file %s: cannot read its security: %w", path, err)
	}
	trusted := trustedIn(filepath.Dir(path))
	if !trusted(sec.Owner) {
		return fmt.Errorf("config file %s is owned by %s, which is neither an administrator nor this user", path, sidName(sec.Owner))
	}
	if w := sec.WritableByOthers(trusted); len(w) > 0 {
		return fmt.Errorf("config file %s is writable by users other than its owner (%s); remove their write access", path, sidNames(w))
	}
	return nil
}

// serviceCanWrite reports whether the gateway's service account can write the configuration file path or put another one
// in its place, and this process is not that account (see ServiceWritten).
func serviceCanWrite(path string) bool {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return false // nothing is read from it
	}
	svc, err := winacl.ServiceSID(safefile.GatewayServiceName)
	if err != nil || winacl.IsSelf(svc) {
		return false
	}
	notService := func(sid *windows.SID) bool { return !sid.Equals(svc) }
	for _, p := range []string{path, filepath.Dir(path)} {
		sec, err := winacl.OfPath(p)
		if err != nil {
			continue // Load reads its security again, and refuses the file
		}
		if sec.Owner != nil && sec.Owner.Equals(svc) || len(sec.WritableByOthers(notService)) > 0 {
			return true
		}
	}
	return false
}

// dirWarnings returns the warnings for the directory dir of the loaded file path (see DirWarnings).
func dirWarnings(dir, path string, _ os.FileInfo) []string {
	sec, err := winacl.OfPath(dir)
	if err != nil {
		return []string{fmt.Sprintf("cannot read the security of the directory %s of config file %s: %v", dir, path, err)}
	}
	trusted := trustedIn(dir)
	var out []string
	if w := sec.WritableByOthers(trusted); len(w) > 0 {
		out = append(out, fmt.Sprintf("the directory %s of config file %s is writable by users other than its owner (%s); remove their write access", dir, path, sidNames(w)))
	}
	if !trusted(sec.Owner) {
		out = append(out, fmt.Sprintf("the directory %s of config file %s is owned by %s, which is neither an administrator nor this user", dir, path, sidName(sec.Owner)))
	}
	return out
}

func sidName(s *windows.SID) string {
	if s == nil {
		return "everyone (no DACL) or an unknown account"
	}
	return s.String()
}

func sidNames(ss []*windows.SID) string {
	names := make([]string, len(ss))
	for i, s := range ss {
		names[i] = sidName(s)
	}
	return strings.Join(names, ", ")
}
