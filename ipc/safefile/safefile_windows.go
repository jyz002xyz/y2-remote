//go:build windows

package safefile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"golang.org/x/sys/windows"
)

// The Windows implementation of the rules in safefile.go. Every check is made on an open handle that was opened with
// FILE_FLAG_OPEN_REPARSE_POINT, so a symbolic link or junction is examined itself (and refused), never followed.

const shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

// EnsureDir prepares dir (missing parents are created too) with a private DACL and checks that it is a directory
// owned by us and not a symbolic link or junction. A DACL that grants access to anyone else is replaced with the
// private one (the equivalent of removing group and other permissions).
func EnsureDir(dir string) error {
	if IsServiceDir(dir) {
		return EnsureServiceDir(dir)
	}
	// A directory inside the service layout (for example ...\gateway\credentials): the service directories above it
	// are checked every time, not only when something has to be created in them
	if root := ServiceRoot(); isInside(dir, root) {
		if err := EnsureServiceDir(root); err != nil {
			return err
		}
	}
	if err := mkdirAllPrivate(dir); err != nil {
		return err
	}
	h, fixable, err := openChecked(dir, windows.FILE_READ_ATTRIBUTES, windows.OPEN_EXISTING, nil, true)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return checkHandle(h, dir, true, fixable)
}

// CheckFile checks that path is a regular file owned by us (symbolic links are not allowed) and makes its DACL private
// if it is looser. If the file does not exist, the error wraps os.ErrNotExist.
func CheckFile(path string) error {
	h, fixable, err := openChecked(path, windows.FILE_READ_ATTRIBUTES, windows.OPEN_EXISTING, nil, false)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return checkHandle(h, path, false, fixable)
}

// OpenAppend opens path for appending (creating it with a private DACL if needed) after EnsureDir on its directory.
// The file must be a regular file owned by us; a symbolic link is refused.
func OpenAppend(path string) (*os.File, error) {
	if err := EnsureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	sa, err := winacl.PrivateAttributes(false)
	if err != nil {
		return nil, err
	}
	h, fixable, err := openChecked(path, windows.FILE_APPEND_DATA|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.OPEN_ALWAYS, sa, false)
	if err != nil {
		return nil, err
	}
	if err := checkHandle(h, path, false, fixable); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return newFile(h, path)
}

// ReadFile reads path, refusing a symbolic link and a file that is not a regular file owned by us.
// If the file does not exist, the error wraps os.ErrNotExist.
func ReadFile(path string) ([]byte, error) {
	h, fixable, err := openChecked(path, windows.GENERIC_READ, windows.OPEN_EXISTING, nil, false)
	if err != nil {
		return nil, err
	}
	if err := checkHandle(h, path, false, fixable); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	f, err := newFile(h, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

// WriteFileAtomic writes data to path atomically after EnsureDir on its directory: it writes a temporary file (private
// DACL) in the same directory, flushes it and moves it over path with MoveFileEx(MOVEFILE_REPLACE_EXISTING |
// MOVEFILE_WRITE_THROUGH). If path already exists it must be a regular file owned by us (a symbolic link is refused
// rather than replaced). A failure leaves the old file intact.
func WriteFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err := EnsureDir(dir); err != nil {
		return err
	}
	h, _, oerr := openChecked(path, windows.FILE_READ_ATTRIBUTES, windows.OPEN_EXISTING, nil, false)
	if oerr == nil {
		// kind and owner only, as on Unix: the replacement gets a private DACL anyway
		cerr := checkKindOwner(h, path, false)
		windows.CloseHandle(h)
		if cerr != nil {
			return cerr
		}
	} else if !errors.Is(oerr, os.ErrNotExist) {
		return oerr
	}

	sa, err := winacl.PrivateAttributes(false)
	if err != nil {
		return err
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp-"+hex.EncodeToString(rnd[:]))
	th, _, err := openChecked(tmp, windows.GENERIC_WRITE, windows.CREATE_NEW, sa, false)
	if err != nil {
		return err
	}
	f, err := newFile(th, tmp)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	from, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err = windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return &os.LinkError{Op: "MoveFileEx", Old: tmp, New: path, Err: err}
	}
	return nil
}

// openChecked opens path with access plus READ_CONTROL (and WRITE_DAC when it can be had, reported as fixable),
// without following a reparse point. sa is used only when the file is created. A missing file gives an error that
// wraps os.ErrNotExist.
func openChecked(path string, access, creation uint32, sa *windows.SecurityAttributes, dir bool) (windows.Handle, bool, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return windows.InvalidHandle, false, &os.PathError{Op: "open", Path: path, Err: err}
	}
	flags := uint32(windows.FILE_ATTRIBUTE_NORMAL | windows.FILE_FLAG_OPEN_REPARSE_POINT)
	if dir {
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS // required to open a directory
	}
	open := func(a uint32) (windows.Handle, error) {
		return windows.CreateFile(p, a|windows.READ_CONTROL, shareAll, sa, creation, flags, 0)
	}
	h, err := open(access | windows.WRITE_DAC)
	if err == nil {
		return h, true, nil
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) && creation == windows.OPEN_EXISTING {
		// Not allowed to change the DACL (normally: not our file). Open without it so the checks can say why
		if h, err2 := open(access); err2 == nil {
			return h, false, nil
		}
	}
	return windows.InvalidHandle, false, &os.PathError{Op: "open", Path: path, Err: err}
}

// checkHandle checks an open file or directory and makes its DACL private (tightenDACL): see checkKindOwner and
// tighten.
func checkHandle(h windows.Handle, path string, dir, fixable bool) error {
	if err := checkKindOwner(h, path, dir); err != nil {
		return err
	}
	return tighten(h, path, dir, fixable)
}

// checkKindOwner checks that h is not a reparse point, is a directory (dir) or a regular file, and is owned by us.
func checkKindOwner(h windows.Handle, path string, dir bool) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a symbolic link or junction (not allowed)", path)
	}
	isDir := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if dir && !isDir {
		return fmt.Errorf("%s is not a directory (symbolic links are not allowed)", path)
	}
	if !dir {
		if t, err := windows.GetFileType(h); err != nil || t != windows.FILE_TYPE_DISK || isDir {
			return fmt.Errorf("%s is not a regular file (symbolic links are not allowed)", path)
		}
	}
	sec, err := winacl.OfHandle(h)
	if err != nil {
		return fmt.Errorf("cannot read the security of %s: %w", path, err)
	}
	if !winacl.IsSelf(sec.Owner) {
		owner := "nobody"
		if sec.Owner != nil {
			owner = sec.Owner.String()
		}
		return fmt.Errorf("%s is not owned by the current user (owner %s)", path, owner)
	}
	return nil
}

// tighten replaces a DACL that grants access to anyone but the current user with the private one (the equivalent of
// chmod 0600/0700). fixable says whether h was opened with WRITE_DAC; without it a loose DACL is an error.
func tighten(h windows.Handle, path string, dir, fixable bool) error {
	sec, err := winacl.OfHandle(h)
	if err != nil {
		return fmt.Errorf("cannot read the security of %s: %w", path, err)
	}
	user, err := winacl.CurrentUser()
	if err != nil {
		return err
	}
	if sec.IsPrivate(user) {
		return nil
	}
	if !fixable {
		return fmt.Errorf("%s is accessible by other users and its DACL cannot be changed", path)
	}
	if err := winacl.SetPrivate(h, dir); err != nil {
		return fmt.Errorf("cannot make %s private: %w", path, err)
	}
	return nil
}

// mkdirAllPrivate creates dir and its missing parents, each with a private DACL. Existing directories are left as
// they are (EnsureDir checks dir itself afterwards).
func mkdirAllPrivate(dir string) error {
	dir = filepath.Clean(dir)
	if _, err := os.Lstat(dir); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if IsServiceDir(parent) {
			if err := EnsureServiceDir(parent); err != nil {
				return err
			}
		} else if err := mkdirAllPrivate(parent); err != nil {
			return err
		}
	}
	sa, err := winacl.PrivateAttributes(true)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

func newFile(h windows.Handle, path string) (*os.File, error) {
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("%s: invalid handle", path)
	}
	return f, nil
}
