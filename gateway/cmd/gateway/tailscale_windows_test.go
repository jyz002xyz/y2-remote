//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The tailscale command is not looked up in PATH: the gateway runs as a service account that others must not reach
func TestTailscaleProgramNotFromPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tailscale.exe"), []byte("MZ"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("ProgramFiles", dir) // nor does a variable of the environment decide
	p, _ := tailscaleProgram()
	if !filepath.IsAbs(p) || strings.HasPrefix(strings.ToLower(p), strings.ToLower(dir)) || !strings.HasSuffix(p, `\Tailscale\tailscale.exe`) {
		t.Fatalf("the program is %q", p)
	}
}
