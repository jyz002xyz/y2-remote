//go:build windows

package conffile

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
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

// checkFileSecurity refuses a configuration file that is owned by an untrusted account or whose DACL lets any other
// account write it.
func checkFileSecurity(f *os.File, path string, _ os.FileInfo) error {
	sec, err := winacl.OfHandle(windows.Handle(f.Fd()))
	if err != nil {
		return fmt.Errorf("config file %s: cannot read its security: %w", path, err)
	}
	if !trusted(sec.Owner) {
		return fmt.Errorf("config file %s is owned by %s, which is neither an administrator nor this user", path, sidName(sec.Owner))
	}
	if w := sec.WritableByOthers(trusted); len(w) > 0 {
		return fmt.Errorf("config file %s is writable by users other than its owner (%s); remove their write access", path, sidNames(w))
	}
	return nil
}

// dirWarnings returns the warnings for the directory dir of the loaded file path (see DirWarnings).
func dirWarnings(dir, path string, _ os.FileInfo) []string {
	sec, err := winacl.OfPath(dir)
	if err != nil {
		return []string{fmt.Sprintf("cannot read the security of the directory %s of config file %s: %v", dir, path, err)}
	}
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
