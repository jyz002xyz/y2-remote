//go:build linux || darwin

package ipc

import (
	"path/filepath"
	"strings"
	"testing"
)

// A socket path that does not fit in sun_path is refused with a clear message before bind or connect.
func TestSocketPathLength(t *testing.T) {
	if err := checkSocketPathLen("/" + strings.Repeat("a", maxSocketPathLen-1)); err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(t.TempDir(), strings.Repeat("a", maxSocketPathLen))
	if err := checkSocketPathLen(long); err == nil {
		t.Fatal("a path longer than sun_path was accepted")
	}
	if l, err := Listen(long); err == nil || !strings.Contains(err.Error(), "too long") {
		if l != nil {
			l.Close()
		}
		t.Fatalf("Listen: %v", err)
	}
	if c, err := Dial(long); err == nil || !strings.Contains(err.Error(), "too long") {
		if c != nil {
			c.Close()
		}
		t.Fatalf("Dial: %v", err)
	}
}
