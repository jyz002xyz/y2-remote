//go:build windows

package ipc

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

func TestDefaultPathsWindows(t *testing.T) {
	rt := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", rt)
	t.Setenv(SandboxEnv, "1")
	if p, err := DefaultAdminSocketPath(); err != nil || p != filepath.Join(rt, "y2-remote", "admin.sock") {
		t.Fatalf("admin with XDG_RUNTIME_DIR: %q %v", p, err)
	}
	if p, err := DefaultSocketPath(); err != nil || p != filepath.Join(rt, "y2-remote", "helper.sock") {
		t.Fatalf("helper with XDG_RUNTIME_DIR: %q %v", p, err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if p, err := DefaultSocketPath(); err != nil || p != HelperAuto {
		t.Fatalf("helper: %q %v", p, err)
	}
	p, err := DefaultAdminSocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if useServiceAdminPipe() {
		// a machine where the gateway service is installed: clients use the service's admin pipe
		if p != ServiceAdminPipe {
			t.Fatalf("admin with the gateway service installed: %q", p)
		}
	} else if sid, name, err := ParseUserPipeName(p); err != nil || sid != selfUser(t).String() || name != "admin" {
		t.Fatalf("admin: %q %q %q %v", p, sid, name, err)
	}
	// The defaults are the service layout; the path built here must be the one safefile treats as the service root
	t.Setenv("ProgramData", `C:\ProgramData`)
	d, err := defaultUserDir("windows", false, os.Getenv)
	if err != nil || d != safefile.ServiceRoot() {
		t.Fatalf("config: %q %v (service root %q)", d, err, safefile.ServiceRoot())
	}
	if d, err := defaultUserDir("windows", true, os.Getenv); err != nil || d != filepath.Join(safefile.ServiceRoot(), "state") {
		t.Fatalf("state: %q %v", d, err)
	}
}

// roundTrip accepts one connection on l, dials it with dial and passes a line through.
func roundTrip(t *testing.T, l net.Listener, dial func() (net.Conn, error)) {
	t.Helper()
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
	c, err := dial()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := <-accepted
	if s == nil {
		t.Fatal("no server connection")
	}
	defer s.Close()
	if _, err := c.Write([]byte("ping\n")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 5)
	if _, err := io.ReadFull(s, b); err != nil || string(b) != "ping\n" {
		t.Fatalf("%q %v", b, err)
	}
}

// Same-user pipes by name and by a filesystem-style path; one instance at a time, each request gets the next one.
func TestSameUserPipeRoundTrip(t *testing.T) {
	name, err := UserPipeName(selfUser(t).String(), "t"+strconv.Itoa(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{name, filepath.Join(t.TempDir(), "run", "admin.sock")} {
		l, err := ListenSameUser(p)
		if err != nil {
			t.Fatal(err)
		}
		if l2, err := ListenSameUser(p); err == nil {
			l2.Close()
			t.Fatalf("%s: a second listener on the same name succeeded", p)
		}
		for range 3 {
			roundTrip(t, l, func() (net.Conn, error) { return DialSameUser(p) })
		}
		// A helper started by hand as the same user: DialHelper with a same-user endpoint
		roundTrip(t, l, func() (net.Conn, error) { return DialHelper(p) })
		l.Close()
	}
}

func TestSameUserRefusesOtherPipes(t *testing.T) {
	other, err := AdminPipeName("S-1-5-18")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{other, `\\.\pipe\something-else`, `\\.\pipe\y2-remote-0-user`} {
		if l, err := ListenSameUser(name); err == nil {
			l.Close()
			t.Errorf("%s: listening was allowed", name)
		}
		if name == `\\.\pipe\y2-remote-0-user` {
			continue // a helper pipe name: Dial refuses it too, DialHelper treats it as a helper
		}
		if c, err := DialSameUser(name); err == nil {
			c.Close()
			t.Errorf("%s: dialling was allowed", name)
		}
	}
}

// DialHelper refuses a helper pipe of a session other than the active console session before connecting (the test
// pipes use a random session; the server checks themselves are TestPipeServerChecks).
func TestDialHelperRefusesOtherSessions(t *testing.T) {
	for _, role := range []string{PipeRoleUser, PipeRoleSecure} {
		name := testPipeName(t, role)
		l, err := ListenPipe(name, selfUser(t))
		if err == nil {
			defer l.Close()
		} else if role != PipeRoleSecure { // that one needs an elevated administrator; dialling is refused before it anyway
			t.Fatal(err)
		}
		c, err := DialHelper(name)
		if err == nil {
			c.Close()
			t.Fatalf("%s: a helper pipe outside the console session was accepted", role)
		}
		if !strings.Contains(err.Error(), "console session") && !strings.Contains(err.Error(), "attached to the console") {
			t.Fatalf("%s: unexpected error: %v", role, err)
		}
	}
}
