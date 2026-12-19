//go:build linux || darwin

package ipc

import (
	"os"
	"strings"
	"testing"
)

// TestGuardDefaultPath checks the test-side guard: without a sandbox, using a default path panics; after
// TestSandbox, the default paths point inside the temporary directories.
func TestGuardDefaultPath(t *testing.T) {
	for _, k := range []string{SandboxEnv, "XDG_RUNTIME_DIR", "HOME"} {
		old, had := os.LookupEnv(k)
		t.Cleanup(func() {
			if had {
				os.Setenv(k, old)
			} else {
				os.Unsetenv(k)
			}
		})
	}
	os.Unsetenv(SandboxEnv)
	func() {
		defer func() {
			r := recover()
			if r == nil || !strings.Contains(r.(string), "without a sandbox") {
				t.Fatalf("expected a panic from the guard, got %v", r)
			}
		}()
		DefaultAdminSocketPath()
	}()

	done := TestSandbox()
	defer done()
	p, err := DefaultAdminSocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(p, os.Getenv("XDG_RUNTIME_DIR")+"/") || !strings.Contains(p, "y2-remote-test-") {
		t.Fatalf("default socket path is not inside the sandbox: %s", p)
	}
}
