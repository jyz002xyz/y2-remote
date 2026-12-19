//go:build windows

package safefile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
)

// useProgramData points %ProgramData% at a new temporary directory for the test, so the service layout is created
// and checked there and never in the real %ProgramData%.
func useProgramData(t *testing.T) string {
	t.Helper()
	pd := t.TempDir()
	t.Setenv("ProgramData", pd)
	if ServiceRoot() != filepath.Join(pd, "y2-remote", "gateway") {
		t.Fatalf("service root %s", ServiceRoot())
	}
	return pd
}

func elevated(t *testing.T) bool {
	t.Helper()
	o, err := winacl.DefaultOwner()
	if err != nil {
		t.Fatal(err)
	}
	return winacl.IsSystemOrAdministrators(o)
}

// Missing service directories are created only by SYSTEM or an elevated administrator; then the gateway's own files
// go inside them with the private rules.
func TestServiceLayoutCreate(t *testing.T) {
	useProgramData(t)
	root := ServiceRoot()
	err := EnsureDir(filepath.Join(root, "credentials"))
	t.Logf("elevated=%v", elevated(t))
	if !elevated(t) {
		if err == nil || !strings.Contains(err.Error(), "installer") {
			t.Fatalf("created without elevation: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(root), root} {
		if err := CheckServiceDir(d); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
	}
	if err := WriteFileAtomic(filepath.Join(root, "credentials", "x.json"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(filepath.Join(root, "gateway.conf"), []byte("# test\n")); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(root); err != nil {
		t.Fatalf("the root itself: %v", err)
	}
}

// A directory that someone else created first (squatting) is refused, never repaired.
func TestServiceLayoutRefusesSquatted(t *testing.T) {
	pd := useProgramData(t)
	top := filepath.Join(pd, "y2-remote")
	for name, prepare := range map[string]func(){
		// what a user gets from %ProgramData%'s inherited entries (or any folder made without a DACL of its own)
		"inherited DACL": func() {},
		// a protected DACL that still lets Users in
		"Users allowed": func() { setDACL(t, top, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;BU)") },
		// CREATOR OWNER would give whoever creates something inside it full control
		"CREATOR OWNER": func() { setDACL(t, top, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICIIO;FA;;;CO)") },
	} {
		os.RemoveAll(top)
		if err := os.Mkdir(top, 0o700); err != nil {
			t.Fatal(err)
		}
		prepare()
		before, _ := winacl.OfPath(top)
		err := EnsureDir(filepath.Join(ServiceRoot(), "credentials"))
		if err == nil || !strings.Contains(err.Error(), "cannot be used") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Lstat(ServiceRoot()); err == nil {
			t.Errorf("%s: created the gateway directory inside a refused one", name)
		}
		after, _ := winacl.OfPath(top)
		if before != nil && after != nil && len(before.ACEs) != len(after.ACEs) {
			t.Errorf("%s: the DACL was changed", name)
		}
	}
}

// A junction in place of a service directory is refused.
func TestServiceLayoutRefusesJunction(t *testing.T) {
	pd := useProgramData(t)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(pd, "y2-remote")); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
	if err := EnsureDir(ServiceRoot()); err == nil {
		t.Fatal("a symbolic link was accepted")
	}
}
