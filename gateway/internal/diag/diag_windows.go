//go:build windows

package diag

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// On Windows the state directory is private to the gateway's account (safefile.EnsureDir), and so are the files in
// it. The diagnostics are read by an administrator (the owner checking a key's path), so this one file gets a
// protected DACL of its own: full control for the gateway's account and SYSTEM, read for administrators. Nobody
// else can open it (access to a file does not need access to its directory: administrators bypass traverse checking).

// fileSDDL returns the security descriptor of the file for the account self.
func fileSDDL(self *windows.SID) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;" + self.String() + ")(A;;FR;;;BA)"
}

// checkRegular refuses a symbolic link, junction or anything but a regular file. A missing file is fine.
func checkRegular(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func readFile(path string) ([]byte, error) {
	if err := checkRegular(path); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// writeFile writes a temporary file with the DACL above in the same directory, flushes it and moves it over path
// (a move keeps the moved file's security descriptor).
func writeFile(dir, path string, data []byte) (err error) {
	if err := safefile.EnsureDir(dir); err != nil {
		return err
	}
	if err := checkRegular(path); err != nil {
		return err
	}
	tok := windows.GetCurrentProcessToken()
	user, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(fileSDDL(user.User.Sid))
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	tmp := filepath.Join(dir, "."+FileName+"."+strconv.FormatInt(time.Now().UnixNano(), 36)+".tmp")
	name, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	f := os.NewFile(uintptr(h), tmp)
	defer func() {
		if err != nil {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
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
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
