//go:build windows

package winacl

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func sid(t *testing.T, s string) *windows.SID {
	t.Helper()
	v, err := windows.StringToSid(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// The virtual account SID is derived from the service name alone; TrustedInstaller is a published example
func TestServiceSID(t *testing.T) {
	got, err := ServiceSID("TrustedInstaller")
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464" {
		t.Fatalf("TrustedInstaller: %s", got)
	}
	lower, _ := ServiceSID("trustedinstaller")
	if !lower.Equals(got) {
		t.Fatal("the name is not compared case-insensitively")
	}
	if g, _ := ServiceSID("y2-remote-gateway"); !IsServiceAccount(g) || IsServiceAccount(sid(t, SIDSystem)) {
		t.Fatalf("IsServiceAccount: %s", g)
	}
	if _, err := ServiceSID(""); err == nil {
		t.Fatal("an empty name was accepted")
	}
}

func TestCheckServiceDir(t *testing.T) {
	sys, admins := sid(t, SIDSystem), sid(t, SIDAdministrators)
	svc, _ := ServiceSID("y2-remote-gateway")
	user := sid(t, "S-1-5-21-1-2-3-1001")
	allow := func(s *windows.SID) ACE {
		return ACE{Type: windows.ACCESS_ALLOWED_ACE_TYPE, Mask: windows.GENERIC_ALL, SID: s}
	}
	good := func() *Security {
		return &Security{Owner: admins, Protected: true, ACEs: []ACE{allow(sys), allow(admins), allow(svc)}}
	}
	if err := good().CheckServiceDir(svc); err != nil {
		t.Fatalf("installer layout refused: %v", err)
	}
	s := good()
	s.Owner = sys
	s.ACEs = append(s.ACEs, ACE{Type: windows.ACCESS_DENIED_ACE_TYPE, Mask: windows.GENERIC_ALL, SID: user})
	if err := s.CheckServiceDir(svc); err != nil {
		t.Fatalf("SYSTEM owner with a deny entry refused: %v", err)
	}
	cases := map[string]struct {
		edit func(*Security)
		self *windows.SID
		want string
	}{
		"owned by a user":        {func(s *Security) { s.Owner = user }, svc, "owned by"},
		"owned by the service":   {func(s *Security) { s.Owner = svc }, svc, "owned by"},
		"no owner":               {func(s *Security) { s.Owner = nil }, svc, "owned by nobody"},
		"null DACL":              {func(s *Security) { s.NullDACL = true }, svc, "no DACL"},
		"inherits from parent":   {func(s *Security) { s.Protected = false }, svc, "inherits"},
		"Users":                  {func(s *Security) { s.ACEs = append(s.ACEs, allow(sid(t, "S-1-5-32-545"))) }, svc, "S-1-5-32-545"},
		"Everyone":               {func(s *Security) { s.ACEs = append(s.ACEs, allow(sid(t, "S-1-1-0"))) }, svc, "S-1-1-0"},
		"CREATOR OWNER":          {func(s *Security) { s.ACEs = append(s.ACEs, allow(sid(t, "S-1-3-0"))) }, svc, "S-1-3-0"},
		"Authenticated Users":    {func(s *Security) { s.ACEs = append(s.ACEs, allow(sid(t, "S-1-5-11"))) }, svc, "S-1-5-11"},
		"another user":           {func(s *Security) { s.ACEs = append(s.ACEs, allow(user)) }, svc, user.String()},
		"service not self":       {func(s *Security) {}, nil, svc.String()},
		"object entry":           {func(s *Security) { s.ACEs = append(s.ACEs, ACE{Type: 5, Mask: windows.GENERIC_ALL}) }, svc, "type 5"},
		"TrustedInstaller owner": {func(s *Security) { s.Owner = sid(t, trustedSIDs[2]) }, svc, "owned by"},
	}
	for name, c := range cases {
		s := good()
		c.edit(s)
		err := s.CheckServiceDir(c.self)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (want %q)", name, err, c.want)
		}
	}
}

func TestServiceDirSDDL(t *testing.T) {
	svc, _ := ServiceSID("y2-remote-gateway")
	for _, s := range []*windows.SID{nil, svc} {
		sd, err := windows.SecurityDescriptorFromString(ServiceDirSDDL(s))
		if err != nil {
			t.Fatal(err)
		}
		sec, err := parse(sd)
		if err != nil {
			t.Fatal(err)
		}
		// The owner is left to the creator; with an administrator owner the descriptor passes the check
		sec.Owner = sid(t, SIDAdministrators)
		if err := sec.CheckServiceDir(s); err != nil {
			t.Fatalf("%v: %v", s, err)
		}
	}
}
