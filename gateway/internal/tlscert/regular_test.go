package tlscert

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only regular files of a sensible size are read (opening anything else could wait forever)
func TestLoadRegularFilesOnly(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir, dir, time.Now()); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("a directory: %v", err)
	}
	big := filepath.Join(dir, "big.pem")
	if err := os.WriteFile(big, make([]byte, maxFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big, big, time.Now()); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("a large file: %v", err)
	}
}
