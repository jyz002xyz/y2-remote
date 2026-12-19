//go:build windows

package ipc

import (
	"errors"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"golang.org/x/sys/windows"
)

func TestAdminClientAllowed(t *testing.T) {
	console, _ := windows.StringToSid("S-1-5-21-1-2-3-1001")
	other, _ := windows.StringToSid("S-1-5-21-1-2-3-1002")
	cases := []struct {
		name     string
		admin    bool
		user     *windows.SID
		session  uint32
		cs       uint32
		console  *windows.SID
		allowed  bool
		contains string
	}{
		{"elevated administrator", true, other, 5, 1, console, true, ""},
		{"elevated administrator, nobody at the console", true, other, 5, noConsoleSession, nil, true, ""},
		{"console user in the console session", false, console, 1, 1, console, true, ""},
		{"console user from another session", false, console, 2, 1, console, false, "session 2"},
		{"another standard user", false, other, 1, 1, console, false, "neither"},
		{"nobody at the console", false, console, 1, noConsoleSession, nil, false, "nobody"},
	}
	for _, c := range cases {
		err := adminClientAllowed(c.admin, c.user, c.session, c.cs, c.console)
		if c.allowed != (err == nil) || (err != nil && (!errors.Is(err, ErrPipePeer) || !strings.Contains(err.Error(), c.contains))) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestServiceAdminSDDL(t *testing.T) {
	self, _ := winacl.ServiceSID("y2-remote-gateway")
	console, _ := windows.StringToSid("S-1-5-21-1-2-3-1001")
	for _, c := range []*windows.SID{nil, console} {
		s := serviceAdminSDDL(self, c)
		if _, err := windows.SecurityDescriptorFromString(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		if !strings.HasPrefix(s, "D:P(D;;GA;;;NU)") || strings.Contains(s, ";;;IU)") || strings.Contains(s, ";;;WD)") ||
			strings.Contains(s, ";;;AU)") || strings.Contains(s, ";;;BU)") {
			t.Fatalf("unexpected DACL %s", s)
		}
		if (c != nil) != strings.Contains(s, "S-1-5-21-1-2-3-1001") {
			t.Fatalf("console user entry: %s", s)
		}
	}
}

// The service admin pipe works end to end (the test process plays both the service and the client: the expected
// owner is the test's own default owner), and refuses a pipe owned by someone else than the expected account.
func TestServiceAdminPipe(t *testing.T) {
	saved := serviceAdminOwner
	defer func() { serviceAdminOwner = saved }()
	serviceAdminOwner = func() (*windows.SID, error) { return winacl.DefaultOwner() }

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
