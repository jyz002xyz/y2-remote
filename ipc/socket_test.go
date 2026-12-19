//go:build linux || darwin

package ipc

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListenDialPermissionsAndPeerUID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "y2-remote")
	path := filepath.Join(dir, "helper.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory should be 0700: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket should be 0600: %v %v", fi.Mode(), err)
	}

	accepted := make(chan error, 1)
	go func() {
		c, err := AcceptChecked(l)
		if err == nil {
			c.Close()
		}
		accepted <- err
	}()
	c, err := Dial(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := <-accepted; err != nil {
		t.Fatal(err)
	}

	// Do not Listen twice on a socket that is already listening
	if _, err := Listen(path); err == nil {
		t.Fatal("a second Listen should fail")
	}
}

func TestListenRemovesStaleSocketButNotRegularFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	path := filepath.Join(dir, "helper.sock")
	l, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close() // only the socket file is left behind
	l2, err := Listen(path)
	if err != nil {
		t.Fatalf("a stale socket should be replaced: %v", err)
	}
	l2.Close()

	reg := filepath.Join(dir, "regular")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(reg); err == nil {
		t.Fatal("a regular file should cause an error without being removed")
	}
}

func TestListenTightensDirPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := Listen(filepath.Join(dir, "helper.sock"))
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode should be fixed to 0700: %v", fi.Mode())
	}
}
