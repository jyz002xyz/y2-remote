package ipc

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const testSID = "S-1-5-21-1004336348-1177238915-682003330-1001"

func TestUserPipeName(t *testing.T) {
	n, err := AdminPipeName(testSID)
	if err != nil || n != `\\.\pipe\y2-remote-u-`+testSID+"-admin" {
		t.Fatalf("%q %v", n, err)
	}
	if _, err := AdminPipeName("S-1-5-21-x"); err == nil {
		t.Fatal("an invalid SID was accepted")
	}
	for _, bad := range []string{"", "Admin", "1x", "a-b", "a b", strings.Repeat("a", 41)} {
		if _, err := UserPipeName(testSID, bad); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	for p, want := range map[string][2]string{
		n:                                  {testSID, "admin"},
		`\\.\pipe\y2-remote-u-S-1-5-18-t1`: {"S-1-5-18", "t1"},
	} {
		sid, name, err := ParseUserPipeName(p)
		if err != nil || sid != want[0] || name != want[1] {
			t.Errorf("%q: %q %q %v", p, sid, name, err)
		}
	}
	for _, bad := range []string{
		"", n + "-", n + "x\x00", `\\.\pipe\y2-remote-u-` + testSID, `\\.\pipe\y2-remote-u-S-1--admin`,
		`\\host\pipe\y2-remote-u-` + testSID + "-admin", `\\.\pipe\y2-remote-0-user`, `\\.\pipe\y2-remote-u-` + testSID + `-a\b`,
	} {
		if s, name, err := ParseUserPipeName(bad); err == nil {
			t.Errorf("%q accepted (%q %q)", bad, s, name)
		}
	}
}

func TestUserPipeSDDL(t *testing.T) {
	s, err := UserPipeSDDL("S-1-5-21-1-2-3-1001")
	if err != nil || s != "D:P(D;;GA;;;NU)(A;;GA;;;S-1-5-21-1-2-3-1001)" {
		t.Fatalf("%q %v", s, err)
	}
	if _, err := UserPipeSDDL("(A;;GA;;;WD)"); err == nil {
		t.Fatal("an SDDL fragment was accepted as a SID")
	}
}

func TestLocalPipeName(t *testing.T) {
	a, err := localPipeName(testSID, filepath.Join("run", "y2-remote", "admin.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if sid, name, err := ParseUserPipeName(a); err != nil || sid != testSID || !strings.HasPrefix(name, "p") {
		t.Fatalf("%q: %q %q %v", a, sid, name, err)
	}
	b, _ := localPipeName(testSID, filepath.Join("run", "y2-remote", ".", "admin.sock"))
	c, _ := localPipeName(testSID, filepath.Join("run", "y2-remote", "helper.sock"))
	if a != b || a == c {
		t.Fatalf("paths map to pipes inconsistently: %q %q %q", a, b, c)
	}
	own, _ := AdminPipeName(testSID)
	if p, err := localPipeName(testSID, own); err != nil || p != own {
		t.Fatalf("own pipe: %q %v", p, err)
	}
	other, _ := AdminPipeName("S-1-5-18")
	for _, bad := range []string{other, `\\.\pipe\y2-remote-0-user`, `\\.\pipe\x`, ""} {
		if p, err := localPipeName(testSID, bad); err == nil {
			t.Errorf("%q accepted (%q)", bad, p)
		}
	}
}

func TestResolveHelperAddr(t *testing.T) {
	active := func(s uint32) func() uint32 { return func() uint32 { return s } }
	for _, addr := range []string{HelperAuto, ""} {
		s, role, ok, err := resolveHelperAddr(addr, active(3))
		if err != nil || !ok || s != 3 || role != PipeRoleUser {
			t.Errorf("%q: %d %q %v %v", addr, s, role, ok, err)
		}
	}
	if s, role, ok, err := resolveHelperAddr(HelperAutoSecure, active(3)); err != nil || !ok || s != 3 || role != PipeRoleSecure {
		t.Errorf("%q: %d %q %v %v", HelperAutoSecure, s, role, ok, err)
	}
	if _, _, _, err := resolveHelperAddr(HelperAuto, active(noConsoleSession)); err == nil {
		t.Error("no console session was accepted")
	}
	if _, _, _, err := resolveHelperAddr(HelperAutoSecure, active(noConsoleSession)); err == nil {
		t.Error("no console session was accepted (secure)")
	}
	if _, _, _, err := resolveHelperAddr(HelperAuto, active(maxSessionID+1)); err == nil {
		t.Error("an out-of-range session was accepted")
	}
	s, role, ok, err := resolveHelperAddr(`\\.\pipe\ProtectedPrefix\Administrators\y2-remote-2-secure`, active(3))
	if err != nil || !ok || s != 2 || role != PipeRoleSecure {
		t.Errorf("explicit name: %d %q %v %v", s, role, ok, err)
	}
	for _, other := range []string{filepath.Join("run", "helper.sock"), `\\.\pipe\y2-remote-u-` + testSID + "-helper"} {
		if _, _, ok, err := resolveHelperAddr(other, active(3)); ok || err != nil {
			t.Errorf("%q: should be a same-user endpoint (%v %v)", other, ok, err)
		}
	}
}

func TestDefaultUserDirs(t *testing.T) {
	home := "/home/u"
	if runtime.GOOS == "windows" {
		home = `C:\home\u` // absolute on the system running the test
	}
	env := map[string]string{"HOME": home}
	getenv := func(k string) string { return env[k] }
	j := filepath.Join
	for _, c := range []struct {
		goos  string
		state bool
		want  string
	}{
		{"linux", false, j(home, ".config", "y2-remote")},
		{"linux", true, j(home, ".local", "state", "y2-remote")},
		{"darwin", false, j(home, "Library", "Application Support", "y2-remote")},
		{"darwin", true, j(home, "Library", "Application Support", "y2-remote", "state")},
	} {
		got, err := defaultUserDir(c.goos, c.state, getenv)
		if err != nil || got != c.want {
			t.Errorf("%s state=%v: %q %v (want %q)", c.goos, c.state, got, err, c.want)
		}
	}
	// Windows: the service layout under %ProgramData%; a missing or relative %ProgramData% falls back to C:\ProgramData
	for _, pd := range []string{`D:\Data`, `D:\Data\`, "relative", ""} {
		env["ProgramData"] = pd
		base := `D:\Data`
		if pd == "relative" || pd == "" {
			base = `C:\ProgramData`
		}
		if d, err := defaultUserDir("windows", false, getenv); err != nil || d != base+`\y2-remote\gateway` {
			t.Errorf("ProgramData=%q config: %q %v", pd, d, err)
		}
		if d, err := defaultUserDir("windows", true, getenv); err != nil || d != base+`\y2-remote\gateway\state` {
			t.Errorf("ProgramData=%q state: %q %v", pd, d, err)
		}
	}
	env["HOME"] = "relative"
	if _, err := defaultUserDir("linux", false, getenv); err == nil {
		t.Error("a relative home directory was accepted")
	}
}

func TestCheckConsoleSession(t *testing.T) {
	if err := checkConsoleSession(3, 3); err != nil {
		t.Errorf("the console session was refused: %v", err)
	}
	for _, c := range [][2]uint32{
		{3, 2},                // another session, e.g. a Remote Desktop session
		{3, noConsoleSession}, // during a session switch
		{noConsoleSession, noConsoleSession},
		{maxSessionID + 1, maxSessionID + 1},
	} {
		if err := checkConsoleSession(c[0], c[1]); err == nil {
			t.Errorf("session %d with console %d was accepted", c[0], c[1])
		}
	}
}

func TestIsPersonalAccountSID(t *testing.T) {
	for _, s := range []string{
		testSID,
		"S-1-5-21-1-2-3-500",  // the built-in Administrator
		"S-1-5-21-1-2-3-1002", // a domain or another local user
		"S-1-12-1-1234567890-1234567890-1234567890-1234567890", // Microsoft Entra ID
	} {
		if !isPersonalAccountSID(s) {
			t.Errorf("%s refused", s)
		}
	}
	for _, s := range []string{
		"", "S-1-5-18", "S-1-5-19", "S-1-5-20", "S-1-5-32-544", "S-1-5-4", "S-1-5-14",
		"S-1-5-80-1-2-3-4-5",         // a virtual service account
		"S-1-5-90-0-1",               // Window Manager
		"S-1-5-96-0-1",               // Font Driver Host
		"S-1-5-21-1-2-3-501",         // Guest
		"S-1-5-21-1-2-3-503",         // DefaultAccount
		"S-1-5-21-1-2-3-504",         // WDAGUtilityAccount
		"S-1-5-21-1-2-1001",          // too few sub-authorities
		"S-1-5-21-1-2-3-4-1001",      // too many
		"S-1-12-1-1-2-3",             // too few
		"S-1-5-21-1-2-3-1001-",       // malformed
		"S-1-5-21-1-2-3-99999999999", // out of range
		"S-1-15-2-1-2-3-4",           // an app container
	} {
		if isPersonalAccountSID(s) {
			t.Errorf("%s accepted", s)
		}
	}
}
