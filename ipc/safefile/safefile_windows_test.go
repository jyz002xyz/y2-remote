//go:build windows

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"golang.org/x/sys/windows"
)

// setDACL replaces the DACL of path with the one in sddl (protected, so nothing is inherited).
func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// looseDACL grants the current user full access and everyone read access.
func looseDACL(t *testing.T) string {
	t.Helper()
	u, err := winacl.CurrentUser()
	if err != nil {
		t.Fatal(err)
	}
	return "D:P(A;;FA;;;" + u.String() + ")(A;;FR;;;WD)"
}

// wantPrivate fails unless path is owned by us and only the current user is granted access.
func wantPrivate(t *testing.T, path string) {
	t.Helper()
	sec, err := winacl.OfPath(path)
	if err != nil {
		t.Fatal(err)
	}
	u, err := winacl.CurrentUser()
	if err != nil {
		t.Fatal(err)
	}
	if !winacl.IsSelf(sec.Owner) {
		t.Errorf("%s: owner %v is not the current user", path, sec.Owner)
	}
	if !sec.IsPrivate(u) {
		t.Errorf("%s: the DACL grants access to others: %+v", path, sec.ACEs)
	}
}

// symlinkOrSkip creates a symbolic link, or skips the test if this account may not create one.
func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
}

func TestEnsureDirPrivateAndTightens(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "a", "b")
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	wantPrivate(t, d)
	wantPrivate(t, filepath.Join(base, "a")) // missing parents are created private too
	setDACL(t, d, looseDACL(t))
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	wantPrivate(t, d)
	f := filepath.Join(base, "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(f); err == nil {
		t.Fatal("a file was accepted as a directory")
	}
}

func TestEnsureDirRefusesLinks(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "d")
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	symlinkOrSkip(t, d, link)
	if err := EnsureDir(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("a symbolic link to a directory was accepted: %v", err)
	}
}

func TestOpenAppendWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	p := filepath.Join(dir, "audit.log")
	for _, s := range []string{"one\n", "two\n"} {
		f, err := OpenAppend(p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	b, err := ReadFile(p)
	if err != nil || string(b) != "one\ntwo\n" {
		t.Fatalf("%q %v", b, err)
	}
	wantPrivate(t, p)
	wantPrivate(t, dir)

	// A loose DACL is made private when the file is opened again
	setDACL(t, p, looseDACL(t))
	f, err := OpenAppend(p)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	wantPrivate(t, p)

	other := filepath.Join(dir, "other.log")
	if err := os.WriteFile(other, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.log")
	symlinkOrSkip(t, other, link)
	if _, err := OpenAppend(link); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("appending through a symbolic link was allowed: %v", err)
	}
	if _, err := ReadFile(link); err == nil {
		t.Fatal("reading through a symbolic link was allowed")
	}
}

func TestReadFileAndCheckFileWindows(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadFile(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if err := CheckFile(filepath.Join(dir, "none")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	setDACL(t, p, looseDACL(t))
	if err := CheckFile(p); err != nil {
		t.Fatal(err)
	}
	wantPrivate(t, p)
	if err := CheckFile(dir); err == nil {
		t.Fatal("a directory was accepted as a file")
	}
}

func TestWriteFileAtomicWindows(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "conf")
	p := filepath.Join(dir, "gateway.conf")
	for _, s := range []string{"first", "second"} {
		if err := WriteFileAtomic(p, []byte(s)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(p)
		if err != nil || string(b) != s {
			t.Fatalf("%q %v", b, err)
		}
		wantPrivate(t, p)
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 1 {
		t.Fatalf("temporary files left behind: %v %v", ents, err)
	}

	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.conf")
	symlinkOrSkip(t, target, link)
	if err := WriteFileAtomic(link, []byte("x")); err == nil {
		t.Fatal("a symbolic link was replaced")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("the link target was changed: %q", b)
	}
}
