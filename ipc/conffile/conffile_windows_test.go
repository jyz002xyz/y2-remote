//go:build windows

package conffile

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

func setDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func selfSID(t *testing.T) string {
	t.Helper()
	u, err := winacl.CurrentUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.String()
}

// A configuration file whose DACL lets another account (here: Everyone, or the Users group) write it is refused;
// read access for others and write access for SYSTEM and Administrators are fine.
func TestLoadRefusesFilesOthersCanWrite(t *testing.T) {
	dir := t.TempDir()
	me := selfSID(t)
	for sddl, ok := range map[string]bool{
		"D:P(A;;FA;;;" + me + ")":                         true,
		"D:P(A;;FA;;;" + me + ")(A;;FR;;;WD)":             true,
		"D:P(A;;FA;;;" + me + ")(A;;FA;;;SY)(A;;FA;;;BA)": true,
		"D:P(A;;FA;;;" + me + ")(A;;FW;;;WD)":             false,
		"D:P(A;;FA;;;" + me + ")(A;;0x00000004;;;BU)":     false, // append data
		"D:P(A;;FA;;;" + me + ")(D;;FW;;;BU)":             true,  // a deny entry is not a grant
	} {
		p := write(t, dir, "gateway.conf", "listen = 127.0.0.1:1\n", 0o600)
		setDACL(t, p, sddl)
		fs, _, _, _, _ := newSet()
		_, err := Load(fs, "gateway", []string{"-config=" + p})
		if ok != (err == nil) {
			t.Errorf("%s: %v (want accepted: %v)", sddl, err, ok)
		}
		if err != nil && !strings.Contains(err.Error(), "other than its owner") {
			t.Errorf("%s: unexpected message %v", sddl, err)
		}
		setDACL(t, p, "D:P(A;;FA;;;"+me+")") // so the next write and the cleanup can replace it
	}
}

func TestDirWarningsWindows(t *testing.T) {
	me := selfSID(t)
	for sddl, warn := range map[string]bool{
		"D:P(A;OICI;FA;;;" + me + ")":                   false,
		"D:P(A;OICI;FA;;;" + me + ")(A;OICI;FR;;;BU)":   false,
		"D:P(A;OICI;FA;;;" + me + ")(A;OICI;FA;;;WD)":   true,
		"D:P(A;OICI;FA;;;" + me + ")(A;OICIIO;FA;;;BU)": false, // inherit-only: applies to new files, not the directory
	} {
		dir := t.TempDir()
		p := write(t, dir, "gateway.conf", "listen = 127.0.0.1:1\n", 0o600)
		fs, _, _, _, _ := newSet()
		files, err := Load(fs, "gateway", []string{"-config=" + p})
		if err != nil {
			t.Fatal(err)
		}
		setDACL(t, dir, sddl)
		w := DirWarnings(files)
		if warn != (len(w) == 1) {
			t.Errorf("%s: warnings %q (want a warning: %v)", sddl, w, warn)
		}
		setDACL(t, dir, "D:P(A;OICI;FA;;;"+me+")")
	}
}

// The gateway's service account may write the system configuration (the settings), but no other configuration file, and
// no other service may
func TestLoadServiceAccountWindows(t *testing.T) {
	me := selfSID(t)
	gw, err := winacl.ServiceSID(safefile.GatewayServiceName)
	if err != nil {
		t.Fatal(err)
	}
	other, err := winacl.ServiceSID("another-service")
	if err != nil {
		t.Fatal(err)
	}
	old := SystemDir
	defer func() { SystemDir = old }()
	for name, c := range map[string]struct {
		system bool
		sid    string
		ok     bool
	}{
		"system configuration":          {true, gw.String(), true},
		"another service":               {true, other.String(), false},
		"everyone":                      {true, "WD", false},
		"a configuration given by path": {false, gw.String(), false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			SystemDir = t.TempDir()
			if c.system {
				SystemDir = dir
			}
			p := write(t, dir, "gateway.conf", "listen = 127.0.0.1:1\n", 0o600)
			setDACL(t, p, "D:P(A;;FA;;;"+me+")(A;;FA;;;"+c.sid+")")
			setDACL(t, dir, "D:P(A;OICI;FA;;;"+me+")(A;OICI;FA;;;"+c.sid+")")
			fs, _, _, _, _ := newSet()
			_, err := Load(fs, "gateway", []string{"-config=" + p})
			if (err == nil) != c.ok {
				t.Errorf("Load: %v, want accepted: %v", err, c.ok)
			}
			if w := DirWarnings([]string{p}); (len(w) == 0) != c.ok {
				t.Errorf("warnings %q, want none: %v", w, c.ok)
			}
			args := []string{"-config=" + p}
			if got := ServiceWritten("gateway", args) != ""; got != (c.sid == gw.String()) {
				t.Errorf("ServiceWritten: %v", got)
			}
			setDACL(t, p, "D:P(A;;FA;;;"+me+")")
			if got := ServiceWritten("gateway", args) != ""; got != (c.sid == gw.String()) {
				t.Errorf("ServiceWritten, only the directory: %v", got)
			}
			setDACL(t, dir, "D:P(A;OICI;FA;;;"+me+")")
			if got := ServiceWritten("gateway", args); got != "" {
				t.Errorf("ServiceWritten without the service: %q", got)
			}
		})
	}
}

func TestSystemDirWindows(t *testing.T) {
	if !filepath.IsAbs(SystemDir) || filepath.Base(SystemDir) != "y2-remote" {
		t.Fatalf("SystemDir %q", SystemDir)
	}
}
