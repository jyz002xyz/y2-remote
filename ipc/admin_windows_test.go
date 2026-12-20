//go:build windows

package ipc

import (
	"errors"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

func TestAdminClientAllowed(t *testing.T) {
	person, _ := windows.StringToSid("S-1-5-21-1-2-3-1001")
	system, _ := windows.StringToSid("S-1-5-18")
	service, _ := winacl.ServiceSID("other-service")
	cases := []struct {
		name        string
		admin       bool
		user        *windows.SID
		session     uint32
		interactive bool
		remote      bool
		cs          uint32
		allowed     bool
		contains    string
	}{
		{"elevated administrator", true, person, 5, false, false, 1, true, ""},
		{"elevated administrator, no console session", true, person, 5, true, true, noConsoleSession, true, ""},
		{"console user in the console session", false, person, 1, true, false, 1, true, ""},
		{"user of another session", false, person, 2, true, false, 1, false, "session 2"},
		{"during a session switch", false, person, 1, true, false, noConsoleSession, false, "no session"},
		{"Remote Desktop logon", false, person, 1, true, true, 1, false, "interactive"},
		{"not an interactive logon", false, person, 1, false, false, 1, false, "interactive"},
		{"SYSTEM in the console session", false, system, 1, true, false, 1, false, "personal"},
		{"a service account in the console session", false, service, 1, true, false, 1, false, "personal"},
		{"no user", false, nil, 1, true, false, 1, false, "personal"},
	}
	for _, c := range cases {
		err := adminClientAllowed(c.admin, c.user, c.session, c.interactive, c.remote, c.cs)
		if c.allowed != (err == nil) || (err != nil && (!errors.Is(err, ErrPipePeer) || !strings.Contains(err.Error(), c.contains))) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestServiceAdminSDDL(t *testing.T) {
	self, _ := winacl.ServiceSID("y2-remote-gateway")
	s := serviceAdminSDDL(self)
	if _, err := windows.SecurityDescriptorFromString(s); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	// INTERACTIVE may open the pipe (Accept decides); network logons, everyone, authenticated users and Users may not
	if !strings.HasPrefix(s, "D:P(D;;GA;;;NU)") || !strings.HasSuffix(s, "(A;;GRGW;;;IU)") || strings.Contains(s, ";;;WD)") ||
		strings.Contains(s, ";;;AU)") || strings.Contains(s, ";;;BU)") || !strings.Contains(s, self.String()) {
		t.Fatalf("unexpected DACL %s", s)
	}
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
	if _, err := ListenSameUser(ServiceAdminPipe); err == nil {
		t.Fatal("a second listener on the service admin pipe was allowed")
	}

	owner, _ := winacl.DefaultOwner()
	elevated := winacl.IsSystemOrAdministrators(owner)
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
	case !elevated && r.err != nil && !errors.Is(r.err, ErrPipePeer):
		t.Fatalf("not elevated: unexpected error %v", r.err)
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
