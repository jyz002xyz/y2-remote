//go:build linux || darwin

package conffile

import (
	"fmt"
	"os"
	"syscall"
)

// SystemDir is the location of the system configuration.
const SystemDir = "/etc/y2-remote"

// checkFileSecurity refuses a configuration file that group or others can write, or that is owned by neither root nor
// this user.
func checkFileSecurity(_ *os.File, path string, st os.FileInfo) error {
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("config file %s is writable by users other than its owner (mode %v); fix it with chmod go-w", path, st.Mode().Perm())
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		if uid := int(sys.Uid); uid != 0 && uid != os.Getuid() {
			return fmt.Errorf("config file %s is owned by uid %d, which is neither root nor this user (uid %d)", path, uid, os.Getuid())
		}
	}
	return nil
}

// serviceCanWrite: only on Windows does the gateway have an account of its own.
func serviceCanWrite(string) bool { return false }

// dirWarnings returns the warnings for the directory dir of the loaded file path (see DirWarnings).
func dirWarnings(dir, path string, di os.FileInfo) []string {
	var out []string
	if di.Mode().Perm()&0o022 != 0 && di.Mode()&os.ModeSticky == 0 {
		out = append(out, fmt.Sprintf("the directory %s of config file %s is writable by users other than its owner (mode %v); fix it with chmod go-w %s", dir, path, di.Mode().Perm(), dir))
	}
	if sys, ok := di.Sys().(*syscall.Stat_t); ok {
		if uid := int(sys.Uid); uid != 0 && uid != os.Getuid() {
			out = append(out, fmt.Sprintf("the directory %s of config file %s is owned by uid %d, which is neither root nor this user (uid %d)", dir, path, uid, os.Getuid()))
		}
	}
	return out
}
