//go:build windows

package winacl

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// CurrentUser returns the token user of this process.
var CurrentUser = sync.OnceValues(func() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("cannot read the current user: %w", err)
	}
	return tu.User.Sid.Copy()
})

// tokenOwner mirrors TOKEN_OWNER.
type tokenOwner struct{ Owner *windows.SID }

// DefaultOwner returns the owner this process gives to new objects (TokenOwner). It is the user, except for an
// elevated administrator, whose new objects belong to the Administrators group by default.
var DefaultOwner = sync.OnceValues(func() (*windows.SID, error) {
	t := windows.GetCurrentProcessToken()
	n := uint32(128)
	for range 4 {
		b := make([]byte, n)
		err := windows.GetTokenInformation(t, windows.TokenOwner, &b[0], n, &n)
		if err == nil {
			return (*tokenOwner)(unsafe.Pointer(&b[0])).Owner.Copy()
		}
		if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
			return nil, fmt.Errorf("cannot read the default owner: %w", err)
		}
	}
	return nil, errors.New("cannot read the default owner: buffer too small")
})

// IsSelf reports whether sid is the current user or the default owner of this process's new objects (files this
// process created without an explicit owner).
func IsSelf(sid *windows.SID) bool {
	if sid == nil {
		return false
	}
	if u, err := CurrentUser(); err == nil && sid.Equals(u) {
		return true
	}
	if o, err := DefaultOwner(); err == nil && sid.Equals(o) {
		return true
	}
	return false
}

// ACE is one entry of a DACL.
type ACE struct {
	Type  uint8 // ACCESS_ALLOWED_ACE_TYPE, ACCESS_DENIED_ACE_TYPE, ...
	Flags uint8 // inheritance flags (inheritOnly: the entry applies only to children)
	Mask  windows.ACCESS_MASK
	SID   *windows.SID // nil for entry types whose SID is not at the standard position (object and callback entries)
}

// Security is the owner and DACL of an object.
type Security struct {
	Owner    *windows.SID
	NullDACL bool // no DACL at all: everyone has full access
	ACEs     []ACE
}

// OfHandle reads the owner and DACL of an open file or directory (the handle needs READ_CONTROL).
func OfHandle(h windows.Handle) (*Security, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	return parse(sd)
}

// OfPath reads the owner and DACL of path (following links; for checks that only warn).
func OfPath(path string) (*Security, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	return parse(sd)
}

func parse(sd *windows.SECURITY_DESCRIPTOR) (*Security, error) {
	owner, _, err := sd.Owner()
	if err != nil {
		return nil, fmt.Errorf("cannot read the owner: %w", err)
	}
	s := &Security{}
	if owner != nil {
		if s.Owner, err = owner.Copy(); err != nil {
			return nil, err
		}
	}
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		s.NullDACL = true
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read the DACL: %w", err)
	}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return nil, fmt.Errorf("cannot read DACL entry %d: %w", i, err)
		}
		e := ACE{Type: ace.Header.AceType, Flags: ace.Header.AceFlags, Mask: ace.Mask}
		if e.Type == windows.ACCESS_ALLOWED_ACE_TYPE || e.Type == windows.ACCESS_DENIED_ACE_TYPE {
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if e.SID, err = sid.Copy(); err != nil {
				return nil, err
			}
		}
		s.ACEs = append(s.ACEs, e)
	}
	return s, nil
}

// IsPrivate reports whether only user is granted access: every entry is either a deny entry or an allow entry for
// user. A missing (null) DACL and any other kind of allow entry (object, callback) count as not private.
func (s *Security) IsPrivate(user *windows.SID) bool {
	if s.NullDACL {
		return false
	}
	for _, e := range s.ACEs {
		switch {
		case e.Type == windows.ACCESS_DENIED_ACE_TYPE:
		case e.Type == windows.ACCESS_ALLOWED_ACE_TYPE && e.SID != nil && e.SID.Equals(user):
		default:
			return false
		}
	}
	return true
}

// inheritOnly is INHERIT_ONLY_ACE: the entry does not apply to the object itself, only to what is created in it.
const inheritOnly = 0x08

// trustedSIDs are the accounts that stand in for root when checking configuration files: SYSTEM, the Administrators
// group and TrustedInstaller.
var trustedSIDs = []string{"S-1-5-18", "S-1-5-32-544", "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"}

// IsAdminLike reports whether sid is SYSTEM, the Administrators group or TrustedInstaller.
func IsAdminLike(sid *windows.SID) bool {
	if sid == nil {
		return false
	}
	s := sid.String()
	for _, t := range trustedSIDs {
		if s == t {
			return true
		}
	}
	return false
}

// fileDeleteChild is FILE_DELETE_CHILD (not defined in golang.org/x/sys/windows).
const fileDeleteChild = 0x00000040

// WriteMask is the access that lets someone change or replace a file or directory.
const WriteMask = windows.FILE_WRITE_DATA | windows.FILE_APPEND_DATA | windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES | fileDeleteChild | windows.DELETE | windows.WRITE_DAC |
	windows.WRITE_OWNER | windows.GENERIC_WRITE | windows.GENERIC_ALL

// WritableByOthers returns the SIDs other than trusted that an allow entry grants write access (WriteMask). An entry of
// another allow kind with write access is reported with a nil SID; a null DACL is reported as a single nil SID.
func (s *Security) WritableByOthers(trusted func(*windows.SID) bool) []*windows.SID {
	if s.NullDACL {
		return []*windows.SID{nil}
	}
	var out []*windows.SID
	for _, e := range s.ACEs {
		if e.Type == windows.ACCESS_DENIED_ACE_TYPE || e.Flags&inheritOnly != 0 || e.Mask&WriteMask == 0 {
			continue
		}
		if e.SID != nil && trusted(e.SID) {
			continue
		}
		out = append(out, e.SID)
	}
	return out
}

// privateSDDL returns a security descriptor that makes user the owner and gives only user full access, without
// inheriting from the parent; for a directory the entry is inherited by new files and subdirectories.
func privateSDDL(user *windows.SID, dir bool) string {
	inherit := ""
	if dir {
		inherit = "OICI"
	}
	return "O:" + user.String() + "D:P(A;" + inherit + ";FA;;;" + user.String() + ")"
}

// PrivateAttributes returns security attributes for creating a private file or directory (owner and only user: the
// current user).
func PrivateAttributes(dir bool) (*windows.SecurityAttributes, error) {
	user, err := CurrentUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(privateSDDL(user, dir))
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// SetPrivate replaces the DACL of the open file or directory h with the private one (the handle needs WRITE_DAC).
func SetPrivate(h windows.Handle, dir bool) error {
	user, err := CurrentUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(privateSDDL(user, dir))
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(h, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
