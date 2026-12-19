//go:build windows

package safefile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"golang.org/x/sys/windows"
)

// The service layout on Windows (docs/PLATFORMS.md section 3): the gateway keeps its configuration, passkeys and
// state under %ProgramData%\y2-remote\gateway. %ProgramData% lets every user create folders, so the two directories of
// the layout (%ProgramData%\y2-remote and ...\gateway) are not "ours" in the sense of the rest of this package: they
// belong to SYSTEM or Administrators, with a protected DACL for SYSTEM, Administrators and the gateway's service
// account only (winacl.CheckServiceDir). They are created only by SYSTEM or an elevated administrator (the installer),
// and an existing one that does not pass the check is refused, never repaired: it may have been created by another
// account to take the place of ours. Everything inside them is created by the gateway with the private rules.

// GatewayServiceName is the name of the gateway's Windows service; its virtual account NT SERVICE\y2-remote-gateway
// is the account the service directories grant access to.
const GatewayServiceName = "y2-remote-gateway"

// ProgramData returns %ProgramData% (C:\ProgramData if the variable is missing or not an absolute path), as
// conffile.SystemDir does.
func ProgramData() string {
	d := os.Getenv("ProgramData")
	if d == "" || !filepath.IsAbs(d) {
		d = `C:\ProgramData`
	}
	return filepath.Clean(d)
}

// ServiceRoot returns %ProgramData%\y2-remote\gateway, the gateway's directory in the service layout.
func ServiceRoot() string { return filepath.Join(ProgramData(), "y2-remote", "gateway") }

// IsServiceDir reports whether dir is one of the two directories of the service layout.
func IsServiceDir(dir string) bool {
	root := ServiceRoot()
	return samePath(dir, root) || samePath(dir, filepath.Dir(root))
}

// samePath compares two paths the way NTFS does by default (case-insensitively), after cleaning them.
func samePath(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }

// isInside reports whether path is strictly inside dir (case-insensitively, after cleaning both).
func isInside(path, dir string) bool {
	p, d := filepath.Clean(path), filepath.Clean(dir)
	return len(p) > len(d)+1 && strings.EqualFold(p[:len(d)], d) && p[len(d)] == filepath.Separator
}

// gatewayAccount returns the account the service directories may grant access to besides SYSTEM and Administrators:
// the gateway's virtual account, whoever checks the directory. createServiceDir grants this SID, so a directory created
// by an elevated administrator must pass the check run by that administrator as well as by the service. (An earlier
// version allowed the current user instead, which refused the administrator's own new directory; only a non-elevated
// run had been tested.)
func gatewayAccount() (*windows.SID, error) {
	return winacl.ServiceSID(GatewayServiceName)
}

// EnsureServiceDir checks dir, a directory of the service layout, after creating it (and the layout directory above
// it) if it is missing. Creating needs SYSTEM or an elevated administrator; anyone else gets an error that asks for the
// installer. An existing directory must pass CheckServiceDir.
func EnsureServiceDir(dir string) error {
	dir = filepath.Clean(dir)
	if parent := filepath.Dir(dir); IsServiceDir(parent) {
		if err := EnsureServiceDir(parent); err != nil {
			return err
		}
	}
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		if err := createServiceDir(dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return CheckServiceDir(dir)
}

// createServiceDir creates dir with the service layout's DACL. The owner becomes the creator's default owner, which is
// SYSTEM or the Administrators group only for SYSTEM and an elevated administrator; for anyone else the directory would
// fail CheckServiceDir, so it is not created at all.
func createServiceDir(dir string) error {
	owner, err := winacl.DefaultOwner()
	if err != nil {
		return err
	}
	if !winacl.IsSystemOrAdministrators(owner) {
		return fmt.Errorf("%s does not exist: create it with the installer, or run the gateway once as an administrator", dir)
	}
	// Grant the gateway's virtual account (it is the same SID whether or not the service is installed yet)
	svc, err := gatewayAccount()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(winacl.ServiceDirSDDL(svc))
	if err != nil {
		return err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	// ERROR_ALREADY_EXISTS: someone created it in between; CheckServiceDir decides whether it can be used
	if err := windows.CreateDirectory(p, sa); err != nil && !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

// CheckServiceDir checks an existing directory of the service layout on an open handle: not a symbolic link or
// junction, a directory, and an owner and DACL that pass winacl.CheckServiceDir. Nothing is changed.
func CheckServiceDir(dir string) error {
	h, _, err := openChecked(dir, windows.FILE_READ_ATTRIBUTES, windows.OPEN_EXISTING, nil, true)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil {
		return &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("%s is a symbolic link or junction (not allowed)", dir)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a directory", dir)
	}
	sec, err := winacl.OfHandle(h)
	if err != nil {
		return fmt.Errorf("cannot read the security of %s: %w", dir, err)
	}
	svc, err := gatewayAccount()
	if err != nil {
		return err
	}
	if err := sec.CheckServiceDir(svc); err != nil {
		return fmt.Errorf("%s cannot be used: it %w; it was not created by the installer (remove it as an administrator and reinstall)", dir, err)
	}
	return nil
}
