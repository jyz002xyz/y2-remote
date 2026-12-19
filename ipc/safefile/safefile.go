// Package safefile reads and writes the files y2-remote keeps for itself (state files, the audit log, the settings
// file written by the settings feature) under one set of rules:
//
//   - the directory is ours, not a symbolic link, and 0700 (EnsureDir creates or tightens it)
//   - a file is opened with O_NOFOLLOW and checked on the opened descriptor (regular file, owned by us), so it cannot
//     be swapped for a link between the check and the open
//   - files are written 0600; a rewrite goes through a temporary file and rename, so a failure leaves the old file
package safefile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// EnsureDir prepares dir with mode 0700 (missing parents are created with 0700) and checks that it is a directory
// owned by us and not a symbolic link. Group and other permissions are removed (the owner's bits are left as they
// are, so a directory the owner made read-only stays read-only).
func EnsureDir(dir string) error {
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
	if p := fi.Mode().Perm(); p&0o077 != 0 {
		if err := os.Chmod(dir, p&0o700); err != nil {
			return err
		}
	}
	return nil
}

// CheckFile checks that path is a regular file owned by us (symbolic links are not allowed) and tightens its
// permissions to 0600 if they are looser. If the file does not exist, the error wraps os.ErrNotExist.
func CheckFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	return checkRegular(path, fi, func() error { return os.Chmod(path, 0o600) })
}

// OpenAppend opens path for appending (creating it 0600 if needed) after EnsureDir on its directory. The file must be
// a regular file owned by us; a symbolic link is refused at open time (O_NOFOLLOW).
func OpenAppend(path string) (*os.File, error) {
	if err := EnsureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, linkError(path, err)
	}
	if err := checkOpened(f, path); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// ReadFile reads path, refusing a symbolic link (O_NOFOLLOW) and a file that is not a regular file owned by us.
// If the file does not exist, the error wraps os.ErrNotExist.
func ReadFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, linkError(path, err)
	}
	defer f.Close()
	if err := checkOpened(f, path); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// WriteFileAtomic writes data to path atomically after EnsureDir on its directory: it writes a temporary file (0600)
// in the same directory, fsyncs it, renames it over path and fsyncs the directory. If path already exists it must be
// a regular file owned by us (a symbolic link is refused rather than replaced). A failure leaves the old file intact.
func WriteFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := EnsureDir(dir); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if err := checkRegular(path, fi, nil); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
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
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// checkOpened checks an opened file: a regular file owned by us, tightened to 0600 through the descriptor.
func checkOpened(f *os.File, path string) error {
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	return checkRegular(path, fi, func() error { return f.Chmod(0o600) })
}

// checkRegular checks that fi is a regular file owned by us; if fix is non-nil and the permissions are not 0600, it
// calls fix to tighten them.
func checkRegular(path string, fi os.FileInfo, fix func() error) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file (symbolic links are not allowed)", path)
	}
	if err := checkOwner(path, fi); err != nil {
		return err
	}
	if fix != nil && fi.Mode().Perm() != 0o600 {
		return fix()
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

// linkError turns the error O_NOFOLLOW gives for a symbolic link (ELOOP) into a clear message.
func linkError(path string, err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%s is a symbolic link (not allowed)", path)
	}
	return err
}
