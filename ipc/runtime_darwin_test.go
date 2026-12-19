package ipc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The per-user temporary directory comes from getconf (confstr(_CS_DARWIN_USER_TEMP_DIR)) and is checked.
func TestDarwinUserTempDir(t *testing.T) {
	d, err := darwinUserTempDir()
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(d) || strings.HasSuffix(d, "/") {
		t.Fatalf("unexpected directory %q", d)
	}
	r, err := defaultRuntimeDir()
	if err != nil || r != filepath.Join(d, "y2-remote") {
		t.Fatalf("%q %v", r, err)
	}
}

func TestCheckUserTempDir(t *testing.T) {
	base := t.TempDir()
	ok := filepath.Join(base, "T")
	if err := os.Mkdir(ok, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, err := checkUserTempDir(ok + "/"); err != nil || got != ok {
		t.Fatalf("%q %v", got, err)
	}
	loose := filepath.Join(base, "loose")
	if err := os.Mkdir(loose, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(ok, link); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "relative/T", loose, link, filepath.Join(base, "missing"), ok + "\n/x"} {
		if got, err := checkUserTempDir(bad); err == nil {
			t.Errorf("%q accepted (%q)", bad, got)
		}
	}
}
