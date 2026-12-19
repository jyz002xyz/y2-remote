// Package fsutil handles where files containing secrets are stored (0700 directories, 0600 files, atomic rewrites).
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// EnsurePrivateDir prepares dir with mode 0700 (intermediate directories are also created with 0700)
// and checks that it is owned by us and is not a symbolic link. If the permissions are looser, it fixes them to 0700.
func EnsurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (symbolic links are not allowed)", dir)
	}
	if err := checkOwner(dir, fi); err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// CheckPrivateFile checks that path is a regular file owned by us (symbolic links are not allowed),
// and fixes its permissions to 0600 if they are looser. If the file does not exist, it returns os.ErrNotExist.
func CheckPrivateFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (symbolic links are not allowed)", path)
	}
	if err := checkOwner(path, fi); err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func checkOwner(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("cannot determine the owner of %s", path)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by the current user (uid %d)", path, st.Uid)
	}
	return nil
}

// WriteFileAtomic writes data to path atomically. It writes to a temporary file (0600) in the same directory,
// fsyncs it, replaces path with rename, and then fsyncs the directory. A failure midway leaves the original file intact.
func WriteFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, derr := os.Open(dir)
	if derr == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// ConfigDir returns $XDG_CONFIG_HOME/y2-remote (~/.config/y2-remote if unset).
func ConfigDir() (string, error) { return xdgDir("XDG_CONFIG_HOME", ".config") }

// StateDir returns $XDG_STATE_HOME/y2-remote (~/.local/state/y2-remote if unset).
func StateDir() (string, error) { return xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state")) }

func xdgDir(env, fallback string) (string, error) {
	ipc.GuardDefaultPath(env + " directory")
	if d := os.Getenv(env); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("%s must be an absolute path: %q", env, d)
		}
		return filepath.Join(d, "y2-remote"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, fallback, "y2-remote"), nil
}
