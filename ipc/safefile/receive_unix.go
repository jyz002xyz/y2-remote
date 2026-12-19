//go:build linux || darwin

package safefile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// PartialPrefix starts the names of files still being received (hidden, removed on abort).
const PartialPrefix = ".y2-remote-partial-"

// maxNumbered is the highest "(n)" tried before giving up on a name.
const maxNumbered = 9999

// ErrExist means every candidate name was already taken.
var ErrExist = errors.New("no free file name")

// ReceiveDir is a directory opened for receiving files from another device (docs/CLIPBOARD.md section 6). Files are
// created and renamed relative to the opened directory, so swapping the path for a link after the check has no
// effect.
type ReceiveDir struct {
	f    *os.File
	path string
}

// OpenReceiveDir prepares dir like EnsureDir (0700, ours, not a symbolic link; created if missing) and opens it.
func OpenReceiveDir(dir string) (*ReceiveDir, error) {
	if err := EnsureDir(dir); err != nil {
		return nil, err
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, linkError(dir, err)
	}
	f := os.NewFile(uintptr(fd), dir)
	fi, err := f.Stat()
	if err == nil && !fi.IsDir() {
		err = fmt.Errorf("%s is not a directory", dir)
	}
	if err == nil {
		err = checkOwner(dir, fi)
	}
	if err == nil && fi.Mode().Perm()&0o077 != 0 {
		err = fmt.Errorf("%s is accessible by other users", dir)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return &ReceiveDir{f: f, path: dir}, nil
}

// Path returns the directory's path.
func (d *ReceiveDir) Path() string { return d.path }

// Close closes the directory.
func (d *ReceiveDir) Close() error { return d.f.Close() }

func (d *ReceiveDir) fd() int { return int(d.f.Fd()) }

// CreatePartial creates a new, empty file (0600) with a random hidden name for receiving into, exclusively
// (O_CREAT|O_EXCL|O_NOFOLLOW). It returns the file and its name in the directory.
func (d *ReceiveDir) CreatePartial() (*os.File, string, error) {
	for range 10 {
		var r [8]byte
		if _, err := rand.Read(r[:]); err != nil {
			return nil, "", err
		}
		name := PartialPrefix + hex.EncodeToString(r[:])
		fd, err := unix.Openat(d.fd(), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if errors.Is(err, unix.EEXIST) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		f := os.NewFile(uintptr(fd), name)
		if err := f.Chmod(0o600); err != nil { // the umask may have removed bits; never more than 0600
			f.Close()
			_ = d.Remove(name)
			return nil, "", err
		}
		return f, name, nil
	}
	return nil, "", ErrExist
}

// Commit renames the partial file tmp to name without replacing anything: if name exists it tries "name (2).ext",
// "name (3).ext", ... It returns the name used. name must already be sanitized (SanitizeName).
func (d *ReceiveDir) Commit(tmp, name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '/') || name == "." || name == ".." {
		return "", fmt.Errorf("invalid file name")
	}
	for n := 1; n <= maxNumbered; n++ {
		cand := name
		if n > 1 {
			cand = NumberedName(name, n)
		}
		err := renameNoReplace(d.fd(), tmp, cand)
		if err == nil {
			if derr := d.f.Sync(); derr != nil && !errors.Is(derr, unix.EINVAL) {
				return cand, derr
			}
			return cand, nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return "", err
		}
	}
	return "", ErrExist
}

// Remove removes the file name from the directory (used for partial files).
func (d *ReceiveDir) Remove(name string) error {
	return unix.Unlinkat(d.fd(), name, 0)
}

// RemovePartials removes partial files left behind (for example by a crash). Only regular files with the partial
// prefix are removed.
func (d *ReceiveDir) RemovePartials() error {
	nfd, err := unix.FcntlInt(uintptr(d.fd()), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(nfd), d.path)
	defer f.Close()
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range names {
		if !strings.HasPrefix(n, PartialPrefix) {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(d.fd(), n, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
			continue
		}
		if err := d.Remove(n); err != nil && !errors.Is(err, unix.ENOENT) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// OpenRegular opens path for reading only if it is a regular file: the last component must not be a symbolic link
// (O_NOFOLLOW), opening does not block on FIFOs or devices (O_NONBLOCK), and the type is checked on the opened
// descriptor. Used for files sent to another device; the owner is not checked (the user can read the file anyway).
func OpenRegular(path string) (*os.File, os.FileInfo, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, linkError(path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	fi, err := f.Stat()
	if err == nil && !fi.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// Free returns the bytes available to us on the directory's file system.
func (d *ReceiveDir) Free() (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Fstatfs(d.fd(), &st); err != nil {
		return 0, err
	}
	return freeBytes(&st), nil
}
