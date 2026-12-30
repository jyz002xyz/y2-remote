//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// What an administrator's check-config opens for settings that the service's account wrote stays on this computer
func TestCheckLocalPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "cert.pem")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		file:                               true,
		filepath.Join(dir, "missing", "x"): true, // opening it says so
		`\\127.0.0.1\share\cert.pem`:       false,
		`//127.0.0.1/share/cert.pem`:       false,
		`\\?\UNC\127.0.0.1\share\cert.pem`: false,
		`\\.\pipe\x`:                       false,
		`\??\UNC\127.0.0.1\share\cert.pem`: false,
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err == nil { // needs a privilege or the developer mode
		want[filepath.Join(link, "cert.pem")] = false
	}
	for p, ok := range want {
		if err := checkLocalPath(p); (err == nil) != ok {
			t.Errorf("%s: %v", p, err)
		}
	}
}
