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
		t.Fatalf("ディレクトリは 0700 のはず: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("ソケットは 0600 のはず: %v %v", fi.Mode(), err)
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

	// 待ち受け中のソケットを二重に Listen しない
	if _, err := Listen(path); err == nil {
		t.Fatal("二重 Listen は失敗するはず")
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
	l.Close() // ソケットファイルだけが残る
	l2, err := Listen(path)
	if err != nil {
		t.Fatalf("古いソケットは置き換えられるはず: %v", err)
	}
	l2.Close()

	reg := filepath.Join(dir, "regular")
	if err := os.WriteFile(reg, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(reg); err == nil {
		t.Fatal("通常ファイルは削除せずにエラーにするはず")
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
		t.Fatalf("0700 に直されるはず: %v", fi.Mode())
	}
}
