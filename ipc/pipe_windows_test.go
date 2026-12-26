//go:build windows

package ipc

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"golang.org/x/sys/windows"
)

// testPipeName returns a pipe name that no installed helper uses (session ids of real sessions are small).
func testPipeName(t *testing.T, role string) string {
	t.Helper()
	n, err := PipeName(uint32(60000+os.Getpid()%5000), role)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// handleCount returns the number of handles this process has open.
func handleCount(t *testing.T) uint32 {
	t.Helper()
	var n uint32
	r, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount").
		Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		t.Fatal(err)
	}
	return n
}

func selfUser(t *testing.T) *windows.SID {
	t.Helper()
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sid, err := tu.User.Sid.Copy()
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func selfCheck(t *testing.T) PipeServerCheck {
	t.Helper()
	var sess uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &sess); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return PipeServerCheck{User: selfUser(t), Session: sess, InstallDir: filepath.Dir(exe)}
}

func TestPipeRoundTrip(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// The name is claimed: a second listener (pipe-name squatting) fails
	if l2, err := ListenPipe(name, selfUser(t)); err == nil {
		l2.Close()
		t.Fatal("a second listener on the same name succeeded")
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			t.Errorf("Accept: %v", err)
			close(accepted)
			return
		}
		accepted <- c
	}()
	c, err := DialPipe(name, selfCheck(t), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := <-accepted
	if s == nil {
		t.Fatal("no server connection")
	}
	defer s.Close()

	// HELLO over the pipe
	errc := make(chan error, 1)
	go func() {
		_, err := Handshake(s, Hello{Role: RoleHelper, Platform: PlatformMock}, 2*time.Second)
		errc <- err
	}()
	gc, err := Handshake(c, Hello{Role: RoleGateway}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
	if gc.Remote().Platform != PlatformMock {
		t.Fatalf("remote platform %q", gc.Remote().Platform)
	}

	// Read deadlines work on the pipe (the poller owns the handle)
	if err := c.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read past the deadline: %v", err)
	}
	_ = c.SetReadDeadline(time.Time{})

	// Closing the server end ends the client with EOF; reads after Close are net.ErrClosed
	s.Close()
	if _, err := c.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("read after the server closed: %v", err)
	}
	c.Close()
	if _, err := c.Read(make([]byte, 1)); !IsClosed(err) {
		t.Fatalf("read after Close: %v", err)
	}
}

// Only administrators can create the pipe of the secure helper: no other account can take its name first
func TestSecurePipeNeedsAdministrator(t *testing.T) {
	name := testPipeName(t, PipeRoleSecure)
	withoutElevation(t, func() {
		if l, err := ListenPipe(name, selfUser(t)); err == nil {
			l.Close()
			t.Error("a program that was not elevated created the secure helper's pipe")
		} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("unexpected error: %v", err)
		}
	})
	owner, err := winacl.DefaultOwner()
	if err != nil {
		t.Fatal(err)
	}
	if !winacl.IsSystemOrAdministrators(owner) {
		t.Skip("creating the pipe needs an elevated administrator")
	}
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	l.Close()
}

// A name that is taken is told apart from other failures (the helper then waits for it)
func TestPipeTaken(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ListenPipe(name, selfUser(t)); !errors.Is(err, ErrPipeTaken) {
		t.Fatalf("taken: %v", err)
	}
	// The user helper tries again every second for as long as the name is taken: nothing may be left behind
	before := handleCount(t)
	for i := 0; i < 200; i++ {
		if _, err := ListenPipe(name, selfUser(t)); !errors.Is(err, ErrPipeTaken) {
			t.Fatalf("taken: %v", err)
		}
	}
	if n := handleCount(t); n > before+50 {
		t.Errorf("handles: %d before, %d after 200 failed attempts", before, n)
	}
	l.Close()
	l, err = ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatalf("free again: %v", err)
	}
	l.Close()
}

func TestPipeNextInstanceAfterClose(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for i := 0; i < 2; i++ {
		got := make(chan net.Conn, 1)
		go func() {
			c, err := l.Accept()
			if err != nil {
				t.Errorf("Accept %d: %v", i, err)
			}
			got <- c
		}()
		c, err := DialPipe(name, selfCheck(t), 5*time.Second)
		if err != nil {
			t.Fatalf("dial %d: %v", i, err)
		}
		s := <-got
		if s == nil {
			t.Fatal("no server connection")
		}
		c.Close()
		s.Close()
	}
}

// A client that opens the pending instance and closes it before Accept calls ConnectNamedPipe (ERROR_NO_DATA) must
// not make Accept fail: the next client is accepted on the same name
func TestPipeClientGoneBeforeAccept(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatalf("open the pending instance: %v", err)
	}
	windows.CloseHandle(h)
	type result struct {
		c   net.Conn
		err error
	}
	got := make(chan result, 1)
	go func() {
		c, err := l.Accept()
		got <- result{c, err}
	}()
	c, err := DialPipe(name, selfCheck(t), 5*time.Second)
	if err != nil {
		t.Fatalf("dial after a client that went away: %v", err)
	}
	defer c.Close()
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("Accept: %v", r.err)
		}
		r.c.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("Accept did not return")
	}
}

func TestPipeServerChecks(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if errors.Is(err, net.ErrClosed) {
				return
			}
			if err != nil {
				t.Errorf("Accept: %v", err) // the loop would stop and leave no instance for the next case
				return
			}
			c.Close()
		}
	}()
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		mod  func(*PipeServerCheck)
	}{
		{"wrong user", func(c *PipeServerCheck) { c.User = system }},
		{"wrong session", func(c *PipeServerCheck) { c.Session++ }},
		{"outside the installation directory", func(c *PipeServerCheck) { c.InstallDir = `C:\y2-remote-test-nowhere` }},
	} {
		want := selfCheck(t)
		tc.mod(&want)
		c, err := DialPipe(name, want, 2*time.Second)
		if err == nil {
			c.Close()
			t.Errorf("%s: accepted", tc.name)
			continue
		}
		if !errors.Is(err, ErrPipePeer) {
			t.Errorf("%s: %v (want ErrPipePeer)", tc.name, err)
		}
		time.Sleep(300 * time.Millisecond) // let the listener create the next instance
	}

	// Any personal account as the owner (the user helper): accepted if this process runs as one
	want := selfCheck(t)
	want.User, want.AnyPerson = nil, true
	c, err := DialPipe(name, want, 2*time.Second)
	if isPersonalAccountSID(selfUser(t).String()) {
		if err != nil {
			t.Errorf("any personal account: %v", err)
		} else {
			c.Close()
		}
	} else if err == nil || !errors.Is(err, ErrPipePeer) {
		t.Errorf("any personal account, run as %s: %v (want ErrPipePeer)", selfUser(t).String(), err)
	}

	// An incomplete check is refused before connecting
	for _, w := range []PipeServerCheck{
		{Session: want.Session, InstallDir: want.InstallDir},
		{User: system, AnyPerson: true, Session: want.Session, InstallDir: want.InstallDir},
	} {
		if c, err := DialPipe(name, w, time.Second); err == nil {
			c.Close()
			t.Errorf("incomplete check %+v accepted", w)
		}
	}
}

// Only the listener's own account and the allowed client are in the DACL. The listener can add instances (the name is
// never free while it listens), and its own account is refused as a client.
func TestPipeForOtherAccount(t *testing.T) {
	if selfUser(t).IsWellKnown(windows.WinLocalSystemSid) {
		t.Skip("running as SYSTEM")
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		t.Fatal(err)
	}
	name := testPipeName(t, PipeRoleUser)
	l, err := ListenPipe(name, system)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	h, err := l.create(false)
	if err != nil {
		t.Fatalf("the listener cannot add an instance: %v", err)
	}
	windows.CloseHandle(h)
	refused := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
		refused <- err
	}()
	if c, err := DialPipe(name, selfCheck(t), time.Second); err == nil {
		defer c.Close()
	}
	select {
	case err := <-refused:
		if !errors.Is(err, ErrPipePeer) {
			t.Fatalf("Accept let another account than the allowed one through: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no client arrived")
	}
}

func TestPipeListenerClose(t *testing.T) {
	l, err := ListenPipe(testPipeName(t, PipeRoleUser), selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.Accept()
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	l.Close()
	select {
	case err := <-done:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("Accept after Close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Accept did not return after Close")
	}
}

func TestListenPipeRejectsBadNames(t *testing.T) {
	for _, n := range []string{`\\.\pipe\other`, `\\.\pipe\y2-remote-1-admin`} {
		if l, err := ListenPipe(n, selfUser(t)); err == nil {
			l.Close()
			t.Errorf("ListenPipe(%q) accepted", n)
		}
	}
}
