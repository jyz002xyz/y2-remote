//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

// withoutElevation runs f on a thread whose token has the Administrators group for denying only, as a program that was
// not elevated has it (also when the tests run elevated).
func withoutElevation(t *testing.T, f func()) {
	t.Helper()
	admins, err := windows.StringToSid(winacl.SIDAdministrators)
	if err != nil {
		t.Fatal(err)
	}
	var self, limited windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|
		windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_IMPERSONATE, &self); err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	advapi := windows.NewLazySystemDLL("advapi32.dll")
	deny := windows.SIDAndAttributes{Sid: admins}
	if r, _, err := advapi.NewProc("CreateRestrictedToken").Call(uintptr(self), 0, 1, uintptr(unsafe.Pointer(&deny)),
		0, 0, 0, 0, uintptr(unsafe.Pointer(&limited))); r == 0 {
		t.Fatalf("CreateRestrictedToken: %v", err)
	}
	defer limited.Close()
	runtime.LockOSThread()
	if r, _, err := advapi.NewProc("ImpersonateLoggedOnUser").Call(uintptr(limited)); r == 0 {
		runtime.UnlockOSThread()
		t.Fatalf("ImpersonateLoggedOnUser: %v", err)
	}
	defer func() {
		if err := windows.RevertToSelf(); err != nil {
			panic(err)
		}
		runtime.UnlockOSThread()
	}()
	f()
}

// The admin pipe registers passkeys, which can operate UAC prompts: a program that was not elevated is refused even
// when it can open the pipe and runs as the signed-in user in the console session
func TestServiceAdminNeedsElevation(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	l, err := newPipeListener(name, "D:P(A;;GA;;;"+selfUser(t).String()+")", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.check = checkServiceAdminClient
	accepted := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
		accepted <- err
	}()
	withoutElevation(t, func() {
		c, err := dialPipeChecked(name, 2*time.Second, 0, func(windows.Handle) error { return nil })
		if err != nil {
			t.Errorf("cannot open the pipe: %v", err)
			l.Close()
			return
		}
		defer c.Close()
		select {
		case err := <-accepted:
			if !errors.Is(err, ErrPipePeer) || !strings.Contains(err.Error(), "not an elevated administrator") {
				t.Errorf("a client without elevation: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("no decision about the client")
		}
	})
}

func TestServiceAdminSDDL(t *testing.T) {
	self, _ := winacl.ServiceSID("y2-remote-gateway")
	s := serviceAdminSDDL(self)
	if _, err := windows.SecurityDescriptorFromString(s); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	// Only SYSTEM, the service and (enabled) Administrators may open the pipe
	if want := "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;" + self.String() + ")(A;;0x12019b;;;BA)"; s != want {
		t.Fatalf("unexpected DACL %s", s)
	}
}

// An account that may only open a pipe as a client cannot create a server end of it
func TestClientAccessCreatesNoInstance(t *testing.T) {
	name := testPipeName(t, PipeRoleUser)
	// OWNER_RIGHTS takes away what the owner (this process) has implicitly, INTERACTIVE and Users give the access of
	// a client
	l, err := newPipeListener(name, fmt.Sprintf("D:P(A;;%#x;;;OW)(A;;%#x;;;IU)(A;;%#x;;;BU)",
		pipeClientAccess, pipeClientAccess, pipeClientAccess), selfUser(t))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if h, err := l.create(false); err == nil {
		windows.CloseHandle(h)
		t.Fatal("a second server end was created with the access of a client")
	} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("unexpected error: %v", err)
	}
	accepted := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			c.Close()
		}
		accepted <- err
	}()
	c, err := dialPipeChecked(name, 2*time.Second, 0, func(windows.Handle) error { return nil })
	if err != nil {
		t.Fatalf("a client cannot open the pipe: %v", err)
	}
	defer c.Close() // not before Accept is through: it goes on waiting when a client is gone at once
	select {
	case err := <-accepted:
		if err != nil {
			t.Fatalf("Accept: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the client was not accepted")
	}
}

// If the name of the service admin pipe is taken, listening goes on and gets the pipe once the name is free
func TestServiceAdminPipeTaken(t *testing.T) {
	if serviceInstalled(safefile.GatewayServiceName) {
		t.Skip("the gateway service is installed on this machine and owns the service admin pipe")
	}
	first, err := listenServiceAdmin()
	if err != nil {
		t.Fatal(err)
	}
	second, err := listenServiceAdmin()
	if err != nil {
		t.Fatalf("a taken name stops the gateway: %v", err)
	}
	defer second.Close()
	if _, err := second.Accept(); err == nil || IsPeerRejected(err) {
		t.Fatalf("Accept while the name is taken: %v", err)
	}
	first.Close()
	h, err := second.instance()
	if err != nil {
		t.Fatalf("the name is free but was not claimed: %v", err)
	}
	windows.CloseHandle(h)
}

// The service admin pipe works end to end (the test process plays both the service and the client: the expected
// owner is the test's own default owner), and refuses a pipe owned by someone else than the expected account.
func TestServiceAdminPipe(t *testing.T) {
	saved := serviceAdminOwner
	defer func() { serviceAdminOwner = saved }()
	serviceAdminOwner = func() (*windows.SID, error) { return winacl.DefaultOwner() }
	if serviceInstalled(safefile.GatewayServiceName) {
		t.Skip("the gateway service is installed on this machine and owns the service admin pipe")
	}

	l, err := ListenSameUser(ServiceAdminPipe)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// A second listener gets no client while the first one holds the name (TestServiceAdminPipeTaken)
	if l2, err := ListenSameUser(ServiceAdminPipe); err == nil {
		c, err := l2.Accept()
		l2.Close()
		if err == nil {
			c.Close()
			t.Fatal("a second listener on the service admin pipe was allowed")
		}
	}

	// Asked of the token itself: the default owner does not tell, it can be the user also for an elevated administrator
	// (the CI runners). TestServiceAdminNeedsElevation has the client without elevation in either case
	elevated := windows.GetCurrentProcessToken().IsElevated()
	owner, _ := winacl.DefaultOwner()
	t.Logf("elevated=%v default owner=%v", elevated, owner)
	type result struct {
		err error
	}
	done := make(chan result, 1)
	go func() {
		c, err := AcceptSameUser(l)
		if err == nil {
			buf := make([]byte, 5)
			_, err = c.Read(buf)
			if err == nil && string(buf) != "hello" {
				err = errors.New("wrong data: " + string(buf))
			}
			c.Close()
		}
		done <- result{err}
	}()
	c, err := DialSameUser(ServiceAdminPipe)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	_, _ = c.Write([]byte("hello"))
	r := <-done
	c.Close()
	switch {
	case r.err != nil && strings.Contains(r.err.Error(), "cannot identify the client"):
		// the client could not be identified at all (impersonation failed): the check itself does not work
		t.Fatalf("client identification failed: %v", r.err)
	case elevated && r.err != nil:
		t.Fatalf("an elevated administrator was refused: %v", r.err)
	case !elevated && !errors.Is(r.err, ErrPipePeer):
		t.Fatalf("not elevated, but not refused: %v", r.err)
	}
	t.Logf("elevated=%v accept=%v", elevated, r.err)

	// The client refuses a pipe that is not owned by the expected account (squatting)
	serviceAdminOwner = func() (*windows.SID, error) { return winacl.ServiceSID("y2-remote-gateway") }
	go func() {
		c, err := AcceptSameUser(l)
		if err == nil {
			c.Close()
		}
	}()
	if c, err := DialSameUser(ServiceAdminPipe); err == nil {
		c.Close()
		t.Fatal("a pipe owned by another account was accepted")
	} else if !errors.Is(err, ErrPipePeer) || !strings.Contains(err.Error(), "not by the gateway service") {
		t.Fatalf("unexpected error: %v", err)
	}
}
