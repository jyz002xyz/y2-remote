//go:build windows

package conffile

import (
	"os"
	"path/filepath"
	"testing"
)

// A program is run only if nobody but an administrator (or this user) could have put it there or replaced it
func TestCheckProgram(t *testing.T) {
	me := selfSID(t)
	const others = "(A;;FA;;;BU)"
	own := "D:P(A;;FA;;;" + me + ")"
	for name, c := range map[string]struct {
		file, dir string
		ok        bool
	}{
		"private":            {own, own, true},
		"others may read":    {own + "(A;;FR;;;BU)", own + "(A;;FR;;;BU)", true},
		"others write file":  {own + others, own, false},
		"others write to it": {own, own + others, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, "tool.exe")
			if err := os.WriteFile(p, []byte("MZ"), 0o700); err != nil {
				t.Fatal(err)
			}
			setDACL(t, p, c.file)
			setDACL(t, dir, c.dir)
			if err := CheckProgram(p); (err == nil) != c.ok {
				t.Fatalf("CheckProgram: %v, want accepted: %v", err, c.ok)
			}
			setDACL(t, dir, "D:P(A;OICI;FA;;;"+me+")") // for the cleanup
			setDACL(t, p, own)
		})
	}
	if err := CheckProgram("tool.exe"); err == nil {
		t.Fatal("a name without a directory was accepted")
	}
	if err := CheckProgram(filepath.Join(t.TempDir(), "none.exe")); err == nil {
		t.Fatal("a missing program was accepted")
	}
}
