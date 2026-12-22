//go:build windows

package diag

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// On Windows the file gets a protected DACL: full control for the gateway's account and SYSTEM, read for
// administrators, nobody else; replacing the file keeps it.
func TestStoreWindowsDACL(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	s := NewStore(dir)
	for i := 0; i < 2; i++ {
		if _, err := s.Save(Request{Events: []Event{{Type: "keydown", Code: "KeyA", Target: "sink"}}}, "ref", "12345678"); err != nil {
			t.Fatal(err)
		}
	}
	sd, err := windows.GetNamedSecurityInfo(s.Path(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	got := sd.String()
	// Compared in the form Windows writes (a well-known account's SID comes out as its alias, e.g. LA)
	wsd, err := windows.SecurityDescriptorFromString(fileSDDL(user.User.Sid))
	if err != nil {
		t.Fatal(err)
	}
	want := wsd.String()
	if got != want {
		t.Fatalf("DACL %s, want %s", got, want)
	}
	if !strings.HasPrefix(got, "D:P") || strings.Count(got, "(A;") != 3 {
		t.Fatalf("not a protected DACL with three entries: %s", got)
	}
	m, _ := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if len(m) != 0 {
		t.Fatalf("temporary files left: %v", m)
	}
}
