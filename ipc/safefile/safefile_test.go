//go:build linux || darwin

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureDirTightensAndRefusesLinks(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "a", "b")
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(d); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, want 0700", fi.Mode().Perm())
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDir(link); err == nil {
		t.Fatal("a symbolic link to a directory was accepted")
	}
}

func TestOpenAppend(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	p := filepath.Join(dir, "audit.log")
	f, err := OpenAppend(p)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("one\n")
	f.Close()
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err = OpenAppend(p)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("two\n")
	f.Close()
	b, _ := os.ReadFile(p)
	if string(b) != "one\ntwo\n" {
		t.Fatalf("content %q", b)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}

	// A symbolic link in place of the file is refused and its target is not touched
	target := filepath.Join(t.TempDir(), "target")
	os.WriteFile(target, []byte("keep"), 0o600)
	l := filepath.Join(dir, "link.log")
	if err := os.Symlink(target, l); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenAppend(l); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("symbolic link: err=%v", err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("the link target was changed: %q", b)
	}
}

func TestReadFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "state.json")
	if _, err := ReadFile(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: err=%v", err)
	}
	os.WriteFile(p, []byte("{}"), 0o600)
	if b, err := ReadFile(p); err != nil || string(b) != "{}" {
		t.Fatalf("read: %q %v", b, err)
	}
	l := filepath.Join(dir, "link.json")
	os.Symlink(p, l)
	if _, err := ReadFile(l); err == nil {
		t.Fatal("a symbolic link was read")
	}
	if _, err := ReadFile(dir); err == nil {
		t.Fatal("a directory was read")
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cfg")
	p := filepath.Join(dir, "gateway.conf")
	if err := WriteFileAtomic(p, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if err := WriteFileAtomic(p, []byte("b\n")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	fi, _ := os.Stat(p)
	if string(b) != "b\n" || fi.Mode().Perm() != 0o600 {
		t.Fatalf("content %q mode %v", b, fi.Mode().Perm())
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", di.Mode().Perm())
	}

	// An existing symbolic link is refused, not replaced
	target := filepath.Join(t.TempDir(), "elsewhere")
	os.WriteFile(target, []byte("keep"), 0o600)
	l := filepath.Join(dir, "link.conf")
	os.Symlink(target, l)
	if err := WriteFileAtomic(l, []byte("x")); err == nil {
		t.Fatal("wrote through a symbolic link")
	}
	if fi, err := os.Lstat(l); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symbolic link was replaced")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("the link target was changed: %q", b)
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.Contains(e.Name(), ".tmp-") {
			t.Fatalf("temporary file left: %s", e.Name())
		}
	}
}
