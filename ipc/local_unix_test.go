//go:build linux || darwin

package ipc

import (
	"io"
	"net"
	"path/filepath"
	"testing"
)

func TestSameUserSocketRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "d", "admin.sock")
	l, err := ListenSameUser(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := AcceptSameUser(l)
		if err != nil {
			t.Errorf("Accept: %v", err)
			close(accepted)
			return
		}
		accepted <- c
	}()
	c, err := DialSameUser(path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := <-accepted
	if s == nil {
		t.Fatal("no server connection")
	}
	defer s.Close()
	if _, err := c.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 2)
	if _, err := io.ReadFull(s, b); err != nil || string(b) != "ok" {
		t.Fatalf("%q %v", b, err)
	}
	h, err := DialHelper(path) // the helper connection uses the same checks
	if err != nil {
		t.Fatal(err)
	}
	h.Close()

	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	if _, err := AcceptSameUser(tl); err == nil {
		t.Fatal("a TCP listener was accepted")
	}
}
