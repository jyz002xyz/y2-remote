package ipc

import "testing"

func TestPipeName(t *testing.T) {
	n, err := PipeName(1, PipeRoleUser)
	if err != nil || n != `\\.\pipe\y2-remote-1-user` {
		t.Fatalf("PipeName = %q, %v", n, err)
	}
	n, err = PipeName(0, PipeRoleSecure)
	if err != nil || n != `\\.\pipe\ProtectedPrefix\Administrators\y2-remote-0-secure` {
		t.Fatalf("PipeName = %q, %v", n, err)
	}
	for _, bad := range []struct {
		s    uint32
		role string
	}{{1, "admin"}, {1, ""}, {70000, PipeRoleUser}, {1, "user\\x"}} {
		if _, err := PipeName(bad.s, bad.role); err == nil {
			t.Errorf("PipeName(%d, %q) accepted", bad.s, bad.role)
		}
	}
	s, r, err := ParsePipeName(`\\.\pipe\ProtectedPrefix\Administrators\y2-remote-12-secure`)
	if err != nil || s != 12 || r != PipeRoleSecure {
		t.Fatalf("ParsePipeName = %d %q %v", s, r, err)
	}
	for _, bad := range []string{
		`\\.\pipe\y2-remote-01-user`, `\\.\pipe\y2-remote-1-admin`, `\\host\pipe\y2-remote-1-user`,
		`\\.\pipe\y2-remote-99999-user`, `\\.\pipe\y2-remote-1-user\x`, `\\.\pipe\y2-remote--1-user`, ``,
		`\\.\pipe\y2-remote-12-secure`, // any account can create this one
		`\\.\pipe\ProtectedPrefix\Administrators\y2-remote-1-user`,
	} {
		if _, _, err := ParsePipeName(bad); err == nil {
			t.Errorf("ParsePipeName(%q) accepted", bad)
		}
	}
}

func TestPipeSDDL(t *testing.T) {
	sid := "S-1-5-80-1234567890-1234567890-1234567890-1234567890-1234567890"
	got, err := PipeSDDL(sid)
	if err != nil {
		t.Fatal(err)
	}
	if want := "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;0x12019b;;;" + sid + ")"; got != want {
		t.Fatalf("PipeSDDL = %q, want %q", got, want)
	}
	for _, bad := range []string{"", "WD", "S-1-1-0)(A;;GA;;;WD", "S-1", "S-1-5-", "s-1-5-18", "S-1-5-18 "} {
		if _, err := PipeSDDL(bad); err == nil {
			t.Errorf("PipeSDDL(%q) accepted", bad)
		}
	}
	if !ValidSIDString("S-1-5-18") {
		t.Error("S-1-5-18 rejected")
	}
}

func TestPathInsideDir(t *testing.T) {
	dir := `C:\Program Files\y2-remote`
	for _, ok := range []string{
		`C:\Program Files\y2-remote\helper-windows.exe`,
		`c:\program files\Y2-REMOTE\helper-windows.exe`,
		`C:\Program Files\y2-remote\bin\y2-wincap.exe`,
	} {
		if !PathInsideDir(ok, dir) || !PathInsideDir(ok, dir+`\`) {
			t.Errorf("PathInsideDir(%q) = false", ok)
		}
	}
	for _, bad := range []string{
		`C:\Program Files\y2-remote`,
		`C:\Program Files\y2-remote\`,
		`C:\Program Files\y2-remote-evil\helper.exe`,
		`C:\Program Files\y2-remote\..\evil.exe`,
		`C:\Program Files\y2-remote\.\helper.exe`,
		`C:\Program Files\y2-remote\\helper.exe`,
		`C:\Program Files\y2-remote\helper.exe:ads`,
		`C:\Program Files\y2-remote.\helper.exe`,
		`D:\Program Files\y2-remote\helper.exe`,
		`\\?\C:\Program Files\y2-remote\helper.exe`,
		`\\server\share\y2-remote\helper.exe`,
		`Program Files\y2-remote\helper.exe`,
		``,
	} {
		if PathInsideDir(bad, dir) {
			t.Errorf("PathInsideDir(%q) = true", bad)
		}
	}
	if PathInsideDir(`C:\x\y.exe`, `C:\x\..\x`) || PathInsideDir(`C:\x\y.exe`, `x`) {
		t.Error("an invalid directory was accepted")
	}
}

func TestNTPathToDrive(t *testing.T) {
	const dev = `\Device\HarddiskVolume3`
	for _, tc := range []struct{ path, want string }{
		{dev + `\Program Files\y2-remote\helper-windows.exe`, `C:\Program Files\y2-remote\helper-windows.exe`},
		{`\device\harddiskvolume3\x.exe`, `C:\x.exe`},
	} {
		got, ok := NTPathToDrive(tc.path, dev, "C:")
		if !ok || got != tc.want {
			t.Errorf("NTPathToDrive(%q) = %q, %v; want %q", tc.path, got, ok, tc.want)
		}
	}
	for _, bad := range []struct{ path, dev, drive string }{
		{`\Device\HarddiskVolume33\x.exe`, dev, "C:"}, // another volume with the same prefix
		{`\Device\HarddiskVolume4\x.exe`, dev, "C:"},
		{dev, dev, "C:"},
		{dev + `\`, dev, "C:"},
		{`C:\x.exe`, dev, "C:"},
		{dev + `\x.exe`, dev + `\`, "C:"},
		{dev + `\x.exe`, `HarddiskVolume3`, "C:"},
		{dev + `\x.exe`, dev, "C"},
		{dev + `\x.exe`, dev, "1:"},
		{``, dev, "C:"},
	} {
		if got, ok := NTPathToDrive(bad.path, bad.dev, bad.drive); ok {
			t.Errorf("NTPathToDrive(%q, %q, %q) = %q, accepted", bad.path, bad.dev, bad.drive, got)
		}
	}
	// the result goes through PathInsideDir: ".." after the device is refused there
	if p, ok := NTPathToDrive(dev+`\Program Files\y2-remote\..\evil.exe`, dev, "C:"); ok && PathInsideDir(p, `C:\Program Files\y2-remote`) {
		t.Error("a path with .. passed")
	}
}
