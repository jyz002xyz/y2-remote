package conffile

import (
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func newSet() (*flag.FlagSet, *string, *time.Duration, *bool, *multi) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String(FlagName, "", "")
	l := fs.String("listen", "127.0.0.1:8443", "")
	d := fs.Duration("idle-timeout", 30*time.Minute, "")
	b := fs.Bool("debug", false, "")
	var hosts multi
	fs.Var(&hosts, "allow-host", "")
	return fs, l, d, b, &hosts
}

func write(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestExplicitPath(t *testing.T) {
	cases := []struct {
		args []string
		want string
		ok   bool
	}{
		{nil, "", false},
		{[]string{"-listen", "x"}, "", false},
		{[]string{"-config", "/a"}, "/a", true},
		{[]string{"--config=/b"}, "/b", true},
		{[]string{"-config=none"}, "none", true},
		{[]string{"---config", "/c"}, "", false},
		{[]string{"--", "-config", "/d"}, "", false},
	}
	for _, c := range cases {
		got, ok := ExplicitPath(c.args)
		if got != c.want || ok != c.ok {
			t.Errorf("%v: %q %v", c.args, got, ok)
		}
	}
	if got, ok := Explicit([]string{"-nonsense", "-config", "/a", "--socket=/s"}, "socket"); got != "/s" || !ok {
		t.Errorf("another flag after a mistake: %q %v", got, ok)
	}
}

func TestLoadAndOverride(t *testing.T) {
	dir := t.TempDir()
	p := write(t, dir, "gateway.conf", `# comment
listen = tailscale:8443
idle-timeout = "2m"

allow-host = a.example.net
allow-host = b.example.net
debug = true
`, 0o600)
	fs, l, d, b, hosts := newSet()
	args := []string{"-config", p, "-listen", "127.0.0.1:9000"}
	loaded, err := Load(fs, "gateway", args)
	if err != nil || len(loaded) != 1 {
		t.Fatalf("%v %v", loaded, err)
	}
	if *l != "tailscale:8443" || *d != 2*time.Minute || !*b || len(*hosts) != 2 {
		t.Fatalf("values from the config file: %s %v %v %v", *l, *d, *b, *hosts)
	}
	// The command line overrides
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	if *l != "127.0.0.1:9000" {
		t.Fatalf("not overridden by the command line: %s", *l)
	}
}

func TestLoadNone(t *testing.T) {
	fs, l, _, _, _ := newSet()
	loaded, err := Load(fs, "gateway", []string{"-config", "none"})
	if err != nil || loaded != nil || *l != "127.0.0.1:8443" {
		t.Fatalf("%v %v %s", loaded, err, *l)
	}
}

func TestLoadDefaultPaths(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	os.MkdirAll(filepath.Join(dir, "y2-remote"), 0o700)
	write(t, filepath.Join(dir, "y2-remote"), "helper.conf", "listen = 127.0.0.1:1\n", 0o644)
	ps := Paths("helper")
	if ps[0] != filepath.Join(SystemDir, "helper.conf") || ps[1] != filepath.Join(dir, "y2-remote", "helper.conf") {
		t.Fatalf("%v", ps)
	}
	if _, err := os.Stat(ps[0]); err == nil {
		t.Skip("/etc/y2-remote/helper.conf exists in this environment")
	}
	fs, l, _, _, _ := newSet()
	loaded, err := Load(fs, "helper", nil)
	if err != nil || len(loaded) != 1 || *l != "127.0.0.1:1" {
		t.Fatalf("%v %v %s", loaded, err, *l)
	}
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]struct {
		body string
		mode os.FileMode
		want string
	}{
		"unknown key":       {"listne = x\n", 0o600, "unknown key"},
		"bad value":         {"idle-timeout = abc\n", 0o600, "invalid value"},
		"missing =":         {"listen\n", 0o600, "key = value"},
		"config set":        {"config = /x\n", 0o600, "cannot be set"},
		"writable by other": {"listen = x\n", 0o666, "other than its owner"},
		"writable by group": {"listen = x\n", 0o620, "other than its owner"},
	}
	for name, c := range cases {
		if runtime.GOOS == "windows" && c.mode != 0o600 {
			continue // Windows has no group/other mode bits; conffile_windows_test.go checks DACLs instead
		}
		p := write(t, dir, strings.ReplaceAll(name, " ", "_")+".conf", c.body, c.mode)
		fs, _, _, _, _ := newSet()
		_, err := Load(fs, "gateway", []string{"-config=" + p})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v (should contain %q)", name, err, c.want)
		}
	}
	// A specified file that does not exist is an error
	fs, _, _, _, _ := newSet()
	if _, err := Load(fs, "gateway", []string{"-config", filepath.Join(dir, "nothing.conf")}); err == nil {
		t.Error("no error for a missing file")
	}
	// A directory is rejected
	fs, _, _, _, _ = newSet()
	if _, err := Load(fs, "gateway", []string{"-config", dir}); err == nil {
		t.Error("no error for a directory")
	}
}

// A loaded file in a directory that others can write to gives a warning (the file could be replaced); a sticky
// directory and a 0755 directory do not
func TestDirWarnings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits; conffile_windows_test.go checks DACLs instead")
	}
	for mode, warn := range map[os.FileMode]bool{0o700: false, 0o755: false, 0o775: true, 0o777: true, os.ModeSticky | 0o777: false} {
		dir := t.TempDir()
		p := write(t, dir, "gateway.conf", "listen = 127.0.0.1:1\n", 0o600)
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		fs, _, _, _, _ := newSet()
		files, err := Load(fs, "gateway", []string{"-config=" + p})
		if err != nil {
			t.Fatalf("mode %v: %v", mode, err)
		}
		w := DirWarnings(files)
		if warn != (len(w) == 1) || (warn && !strings.Contains(w[0], "chmod go-w")) {
			t.Errorf("mode %v: warnings %q (want a warning: %v)", mode, w, warn)
		}
		os.Chmod(dir, 0o700)
	}
}
