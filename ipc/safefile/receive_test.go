//go:build linux || darwin

package safefile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSanitizeName(t *testing.T) {
	long := strings.Repeat("あ", 100) + ".pdf" // 300 + 4 bytes
	for _, c := range []struct{ in, want string }{
		{"report.pdf", "report.pdf"},
		{"../../etc/passwd", "_._.._etc_passwd"},
		{"..", "file"},
		{".", "file"},
		{"", "file"},
		{"   ", "file"},
		{"a/b\\c", "a_b_c"},
		{".bashrc", "_bashrc"},
		{"name\x00with\x01control\x7f\u0085chars", "namewithcontrolchars"},
		{"trailing. . .", "trailing"},
		{"  spaced  ", "spaced"},
		{"CON", "_CON"},
		{"con.txt", "_con.txt"},
		{"Com1.tar.gz", "_Com1.tar.gz"},
		{"lpt9", "_lpt9"},
		{"CONSOLE.txt", "CONSOLE.txt"},
		{"evil\u202egpj.exe", "evilgpj.exe"},
		{"zero\u200bwidth", "zerowidth"},
		{"bad\xffutf8", "bad_utf8"},
		{"日本語のファイル.txt", "日本語のファイル.txt"},
	} {
		if got := SanitizeName(c.in); got != c.want {
			t.Errorf("SanitizeName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	got := SanitizeName(long)
	if len(got) > MaxNameBytes || !strings.HasSuffix(got, ".pdf") || !strings.HasPrefix(got, "あ") {
		t.Errorf("long name: %d bytes %q", len(got), got)
	}
	for _, r := range got {
		if r == '\uFFFD' {
			t.Errorf("long name was cut inside a character: %q", got)
		}
	}
	// A very long extension is not kept as such
	got = SanitizeName("a." + strings.Repeat("x", 300))
	if len(got) > MaxNameBytes {
		t.Errorf("long extension: %d bytes", len(got))
	}
}

func TestNumberedName(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{{"a.txt", 2, "a (2).txt"}, {"noext", 3, "noext (3)"}, {"_hidden", 2, "_hidden (2)"}, {"x.tar.gz", 2, "x.tar (2).gz"}} {
		if got := NumberedName(c.in, c.n); got != c.want {
			t.Errorf("NumberedName(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

func receiveFile(t *testing.T, d *ReceiveDir, name, content string) string {
	t.Helper()
	f, tmp, err := d.CreatePartial()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	f.Close()
	got, err := d.Commit(tmp, name)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestReceiveNeverOverwrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Downloads", "y2-remote")
	d, err := OpenReceiveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	names := []string{receiveFile(t, d, "a.txt", "one"), receiveFile(t, d, "a.txt", "two")}
	if names[0] != "a (2).txt" || names[1] != "a (3).txt" {
		t.Fatalf("names %v", names)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "existing" {
		t.Fatalf("existing file changed: %q", b)
	}
	for i, n := range names {
		p := filepath.Join(dir, n)
		fi, err := os.Lstat(p)
		if err != nil || fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
			t.Fatalf("%s: %v %v", n, fi.Mode(), err)
		}
		if b, _ := os.ReadFile(p); string(b) != []string{"one", "two"}[i] {
			t.Fatalf("%s: %q", n, b)
		}
	}
	// No partial files are left
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), PartialPrefix) {
			t.Fatalf("partial file left: %s", e.Name())
		}
	}
}

// A symbolic link with the target name is not replaced or followed
func TestReceiveDoesNotReplaceSymlink(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "recv")
	d, err := OpenReceiveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "x")); err != nil {
		t.Fatal(err)
	}
	if got := receiveFile(t, d, "x", "new"); got != "x (2)" {
		t.Fatalf("name %q", got)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatalf("symlink target changed: %q", b)
	}
	if fi, _ := os.Lstat(filepath.Join(dir, "x")); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was replaced")
	}
}

func TestOpenReceiveDirRefusesSymlinkAndLoosePerms(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if d, err := OpenReceiveDir(link); err == nil {
		d.Close()
		t.Fatal("a symbolic link was accepted as the receive directory")
	}
	// Loose permissions are tightened (EnsureDir)
	loose := filepath.Join(base, "loose")
	if err := os.Mkdir(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o777); err != nil {
		t.Fatal(err)
	}
	d, err := OpenReceiveDir(loose)
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	if fi, _ := os.Stat(loose); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestRemovePartialsAndFree(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "r")
	d, err := OpenReceiveDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	f, tmp, err := d.CreatePartial()
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := os.WriteFile(filepath.Join(dir, "keep.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.RemovePartials(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, tmp)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial file not removed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	if free, err := d.Free(); err != nil || free == 0 {
		t.Fatalf("free %d %v", free, err)
	}
}

func TestOpenRegular(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, fi, err := OpenRegular(p)
	if err != nil || fi.Size() != 1 {
		t.Fatal(fi, err)
	}
	f.Close()
	if err := os.Symlink(p, filepath.Join(dir, "l")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenRegular(filepath.Join(dir, "l")); err == nil {
		t.Fatal("symbolic link accepted")
	}
	if _, _, err := OpenRegular(dir); err == nil {
		t.Fatal("directory accepted")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenRegular(fifo); err == nil {
		t.Fatal("FIFO accepted")
	}
}
