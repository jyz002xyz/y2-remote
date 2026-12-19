// Package fsutil handles where files containing secrets are stored (0700 directories, 0600 files, atomic rewrites).
// The rules themselves live in ipc/safefile, shared with the settings file, the state files and the helper.
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// EnsurePrivateDir prepares dir with mode 0700 (intermediate directories are also created with 0700)
// and checks that it is owned by us and is not a symbolic link. Group and other permissions are removed.
func EnsurePrivateDir(dir string) error { return safefile.EnsureDir(dir) }

// CheckPrivateFile checks that path is a regular file owned by us (symbolic links are not allowed),
// and fixes its permissions to 0600 if they are looser. If the file does not exist, it returns os.ErrNotExist.
func CheckPrivateFile(path string) error { return safefile.CheckFile(path) }

// WriteFileAtomic writes data to path atomically (safefile.WriteFileAtomic: 0600, temporary file and rename,
// an existing symbolic link is refused). A failure midway leaves the original file intact.
func WriteFileAtomic(path string, data []byte) error { return safefile.WriteFileAtomic(path, data) }

// ConfigDir returns $XDG_CONFIG_HOME/y2-remote, or if it is unset the operating system's default
// (ipc.DefaultConfigDir: ~/.config/y2-remote on Linux, ~/Library/Application Support/y2-remote on macOS,
// %ProgramData%\y2-remote\gateway on Windows, the service layout).
func ConfigDir() (string, error) { return xdgDir("XDG_CONFIG_HOME", ipc.DefaultConfigDir) }

// StateDir returns $XDG_STATE_HOME/y2-remote, or if it is unset the operating system's default
// (ipc.DefaultStateDir: ~/.local/state/y2-remote on Linux, ~/Library/Application Support/y2-remote/state on macOS,
// %ProgramData%\y2-remote\gateway\state on Windows).
func StateDir() (string, error) { return xdgDir("XDG_STATE_HOME", ipc.DefaultStateDir) }

func xdgDir(env string, fallback func() (string, error)) (string, error) {
	ipc.GuardDefaultPath(env + " directory")
	if d := os.Getenv(env); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("%s must be an absolute path: %q", env, d)
		}
		return filepath.Join(d, "y2-remote"), nil
	}
	return fallback()
}
