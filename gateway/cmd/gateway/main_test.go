package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// TestMain lets the tests run the gateway's main() in a child process (Y2_TEST_GATEWAY_MAIN=1).
func TestMain(m *testing.M) {
	if os.Getenv("Y2_TEST_GATEWAY_MAIN") == "1" {
		if os.Getenv("Y2_TEST_SERVICE") == "1" { // as systemd does
			os.Setenv("SYSTEMD_EXEC_PID", strconv.Itoa(os.Getpid()))
		}
		main()
		return
	}
	os.Exit(m.Run())
}

// The flags of the test program itself: test.v is boolean, test.run is not
func TestBoolFlags(t *testing.T) {
	if m := boolFlags(); !m["test.v"] || m["test.run"] {
		t.Errorf("%v", m)
	}
}

// runMain runs main() with args in a child process with temporary XDG directories and returns stdout and the exit code.
func runMain(t *testing.T, args ...string) ([]byte, int, string) {
	t.Helper()
	d := t.TempDir()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "Y2_TEST_GATEWAY_MAIN=1", "Y2_TEST_SANDBOX=1",
		"XDG_RUNTIME_DIR="+filepath.Join(d, "run"), "XDG_CONFIG_HOME="+filepath.Join(d, "config"),
		"XDG_STATE_HOME="+filepath.Join(d, "state"))
	for _, s := range []string{"run", "config", "state"} {
		if err := os.Mkdir(filepath.Join(d, s), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var stderr []byte
	out, err := cmd.Output()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
		stderr = ee.Stderr
	} else if err != nil {
		t.Fatal(err)
	}
	// check-config must not create anything (no admin socket, audit log or settings state)
	for _, s := range []string{"run", "state"} {
		if ents, _ := os.ReadDir(filepath.Join(d, s)); len(ents) != 0 {
			t.Errorf("check-config created files in %s: %v", s, ents)
		}
	}
	return out, code, string(stderr)
}

type checkOutput struct {
	Settings  map[string]any `json:"settings"`
	Effective map[string]any `json:"effective"`
	Error     string         `json:"error"`
}

// check-config prints the same settings for a configuration file and for the equivalent flags, and the flags
// override the file
func TestCheckConfig(t *testing.T) {
	web, _ := filepath.Abs("../../../web")
	conf := filepath.Join(t.TempDir(), "gateway.conf")
	body := "listen = 127.0.0.1:18471\nice-port = 18472\nrp-id = localhost\nallow-host = a.example\nallow-host = b.example\n" +
		"idle-timeout = 10m\nweb = " + web + "\n"
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	parse := func(out []byte, code int, stderr string) checkOutput {
		t.Helper()
		var v checkOutput
		if err := json.Unmarshal(out, &v); err != nil {
			t.Fatalf("output (exit %d, %s): %v: %s", code, stderr, err, out)
		}
		return v
	}
	fromFile := parse(runMain(t, "check-config", "-config", conf))
	fromFlags := parse(runMain(t, "check-config", "-config", "none", "-listen", "127.0.0.1:18471", "-ice-port", "18472",
		"-rp-id", "localhost", "-allow-host", "a.example", "-allow-host", "b.example", "-idle-timeout", "10m", "-web", web))
	if fromFile.Error != "" || fromFlags.Error != "" {
		t.Fatalf("errors: %q %q", fromFile.Error, fromFlags.Error)
	}
	// socket paths differ only because each child has its own temporary directory
	for _, v := range []checkOutput{fromFile, fromFlags} {
		delete(v.Settings, "socket")
		delete(v.Settings, "admin-socket")
	}
	if !reflect.DeepEqual(fromFile.Settings, fromFlags.Settings) || !reflect.DeepEqual(fromFile.Effective, fromFlags.Effective) {
		t.Fatalf("file and flags differ:\n%v\n%v", fromFile, fromFlags)
	}
	if fromFile.Effective["idle_timeout"] != "10m0s" || fromFile.Effective["ice"] != "127.0.0.1:18472" {
		t.Fatalf("effective: %v", fromFile.Effective)
	}
	// Flags override the file
	over := parse(runMain(t, "check-config", "-config", conf, "-idle-timeout", "0"))
	if over.Settings["idle-timeout"] != "0s" {
		t.Fatalf("override: %v", over.Settings["idle-timeout"])
	}
	// The clipboard policy the client receives
	clip := parse(runMain(t, "check-config", "-config", conf, "-clipboard-to-client", "none", "-clipboard-max-file", "1GiB"))
	cp, _ := clip.Effective["client"].(map[string]any)["clipboard"].(map[string]any)
	if clip.Error != "" || cp == nil || len(cp["to_client"].([]any)) != 0 || len(cp["to_host"].([]any)) != 3 || cp["max_file"] != float64(1<<30) {
		t.Fatalf("clipboard: %v %q", cp, clip.Error)
	}
	out, code, stderr := runMain(t, "check-config", "-config", conf, "-clipboard-to-host", "html")
	if v := parse(out, code, stderr); code != 1 || !strings.Contains(v.Error, "clipboard-to-host") {
		t.Fatalf("invalid clipboard kind: exit %d %q", code, v.Error)
	}
	// helper-trust = low needs a configured host-layout
	out, code, stderr = runMain(t, "check-config", "-config", conf, "-helper-trust", "low")
	if v := parse(out, code, stderr); code != 1 || !strings.Contains(v.Error, "requires host-layout") {
		t.Fatalf("helper-trust without host-layout: exit %d %q", code, v.Error)
	}
	if v := parse(runMain(t, "check-config", "-config", conf, "-helper-trust", "low", "-host-layout", "us")); v.Error != "" {
		t.Fatalf("helper-trust with host-layout: %q", v.Error)
	}
	// A problem is reported with exit code 1 (here: a certificate that cannot be read)
	out, code, stderr = runMain(t, "check-config", "-config", conf, "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem")
	if v := parse(out, code, stderr); code != 1 || v.Error == "" {
		t.Fatalf("unreadable certificate: exit %d %q", code, v.Error)
	}
}

// A mistake in the configuration ends with the exit code after which the user units do not restart. A crash (2) must not
func TestConfigurationErrorExitCode(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "gateway.conf")
	if err := os.WriteFile(conf, []byte("no-such-key = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-config", conf},
		{"-config", "none", "-no-such-flag"},
		{"-config", "none", "-ice-port", "x"},
		{"-config", "none", "extra"},
		{"-config", "none", "-settings-trial", "1ns"},
	} {
		if _, code, stderr := runMain(t, append([]string{"check-config"}, args...)...); code != conffile.ExitCode || stderr == "" {
			t.Errorf("%q: exit %d: %s", args, code, stderr)
		}
	}
	if _, code, _ := runMain(t, "-h"); code != 0 {
		t.Errorf("-h: exit %d", code)
	}
	// The terminal service, with shell = true not set
	cmd := exec.Command(os.Args[0], "shell-service", "-config", "none")
	d := t.TempDir()
	cmd.Env = append(os.Environ(), "Y2_TEST_GATEWAY_MAIN=1", "Y2_TEST_SANDBOX=1", "XDG_RUNTIME_DIR="+d, "XDG_CONFIG_HOME="+d, "XDG_STATE_HOME="+d)
	if out, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != conffile.ExitCode {
		t.Errorf("shell-service: exit %d: %s", cmd.ProcessState.ExitCode(), out)
	}
	for _, u := range []string{"gateway", "helper", "shell"} {
		b, err := os.ReadFile("../../../deploy/systemd-user/y2-remote-" + u + ".service")
		if err != nil {
			t.Fatal(err)
		}
		var prevent []string
		for l := range strings.Lines(string(b)) {
			if v, ok := strings.CutPrefix(strings.TrimSpace(l), "RestartPreventExitStatus="); ok {
				prevent = append(prevent, strings.Fields(v)...)
			}
		}
		if !slices.Contains(prevent, strconv.Itoa(conffile.ExitCode)) || slices.Contains(prevent, "2") {
			t.Errorf("%s: RestartPreventExitStatus=%v", u, prevent)
		}
		if !strings.Contains(string(b), "\nEnvironment=Y2_REMOTE_NO_RESTART_ON="+strconv.Itoa(conffile.ExitCode)+"\n") {
			t.Errorf("%s: does not tell the program what it knows (conffile.OldUnit)", u)
		}
	}
}

// After too many crashes the gateway ends for good, unless a change of the settings is pending: that may be the cause, so
// it is reverted, and the gateway starts again. Here the settings before are a mistake, which ends the second start
func TestCrashedTooOften(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd")
	}
	unit := "gateway"
	if b, _ := os.ReadFile("/proc/self/cgroup"); len(b) > 0 {
		if u, ok := strings.CutSuffix(filepath.Base(strings.TrimSpace(string(b))), ".service"); ok {
			unit = u
		}
	}
	for _, pending := range []bool{false, true} {
		d := t.TempDir()
		conf := filepath.Join(d, "config", "y2-remote", "gateway.conf")
		state := filepath.Join(d, "state", "y2-remote", "settings-pending.json")
		starts := filepath.Join(d, "run", "y2-remote", unit+".starts")
		write := func(path, content string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		auditLog := filepath.Join(d, "elsewhere", "audit.log")
		write(conf, "no-such-key-either = 1\naudit-log = "+auditLog+"\n")
		write(starts, strings.Repeat(strconv.FormatInt(time.Now().Unix(), 10)+"\n", 5))
		if pending {
			b, _ := json.Marshal(map[string]any{"version": 1, "phase": "trial", "file": conf, "backup": "no-such-key = 1\n", "backup_existed": true,
				"trial_seconds": 120, "deadline": time.Now().Add(time.Minute), "changes": []any{}, "created": time.Now()})
			write(state, string(b))
		}
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "Y2_TEST_GATEWAY_MAIN=1", "Y2_TEST_SANDBOX=1", "Y2_TEST_SERVICE=1", "Y2_REMOTE_NO_RESTART_ON=78",
			"XDG_RUNTIME_DIR="+filepath.Join(d, "run"), "XDG_CONFIG_HOME="+filepath.Join(d, "config"), "XDG_STATE_HOME="+filepath.Join(d, "state"))
		out, _ := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code != 78 || !strings.Contains(string(out), "crashed 5 times") {
			t.Errorf("pending %v: exit %d: %s", pending, code, out)
		}
		if got := strings.Contains(string(out), "no-such-key"); got != pending {
			t.Errorf("pending %v: started again: %v: %s", pending, got, out)
		}
		if _, err := os.Stat(state); !os.IsNotExist(err) {
			t.Errorf("pending %v: the change is still pending: %v", pending, err)
		}
		if _, err := os.Stat(starts); !os.IsNotExist(err) {
			t.Errorf("pending %v: the crashes are still counted: %v", pending, err)
		}
		// Recorded where the settings say, although there is a mistake in them
		b, _ := os.ReadFile(auditLog)
		if !strings.Contains(string(b), `"crash_limit"`) || strings.Contains(string(b), `"settings_revert"`) != pending {
			t.Errorf("pending %v: audit log: %s", pending, b)
		}
	}
}

// A value that cannot be right is a mistake in the configuration (78); what may come back by itself is not (1)
func TestExitCodeOfValues(t *testing.T) {
	for _, c := range []struct {
		code int
		args []string
	}{
		{conffile.ExitCode, []string{"-listen", "192.0.2.1:18471"}},
		{conffile.ExitCode, []string{"-listen", "127.0.0.1:18471", "-ice-port", "18471"}},
		{conffile.ExitCode, []string{"-listen", "127.0.0.1:18471", "-idle-timeout", "1s"}},
		{conffile.ExitCode, []string{"-listen", "127.0.0.1:18471", "-rp-id", "not a name"}},
		{1, []string{"-listen", "127.0.0.1:18471", "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem"}},
		{1, []string{"-listen", "127.0.0.1:18471", "-audit-log", "/dev/null/audit.log"}},
		{1, []string{"-listen", "127.0.0.1:18471", "-web", "/nonexistent"}},
		{conffile.ExitCode, []string{"shell-service", "-shell", "-listen", "192.0.2.1:18471"}},
	} {
		var args []string
		if c.args[0] == "shell-service" {
			args, c.args = c.args[:1], c.args[1:]
		}
		cmd := exec.Command(os.Args[0], slices.Concat(args, []string{"-config", "none", "-web", t.TempDir()}, c.args)...)
		d := t.TempDir()
		cmd.Env = append(os.Environ(), "Y2_TEST_GATEWAY_MAIN=1", "Y2_TEST_SANDBOX=1",
			"XDG_RUNTIME_DIR="+filepath.Join(d, "run"), "XDG_CONFIG_HOME="+filepath.Join(d, "config"), "XDG_STATE_HOME="+filepath.Join(d, "state"))
		done := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
		out, _ := cmd.CombinedOutput()
		done.Stop()
		if got := cmd.ProcessState.ExitCode(); got != c.code {
			t.Errorf("%v: exit %d, want %d: %s", c.args, got, c.code, out)
		}
	}
}

// The allowed network: refused without allow-network, and always with TLS
func TestCheckConfigNetwork(t *testing.T) {
	run := func(args ...string) string {
		t.Helper()
		out, code, _ := runMain(t, append([]string{"check-config", "-config", "none", "-listen", "network:18471", "-rp-id", "example.net", "-allow-host", "host1.example.net"}, args...)...)
		if code != 1 {
			t.Fatalf("exit %d: %s", code, out)
		}
		return string(out)
	}
	if out := run(); !strings.Contains(out, "requires allow-network") {
		t.Error(out)
	}
	if out := run("-allow-network", "10.8.0.0/24"); !strings.Contains(out, "must be a range and what identifies the network") {
		t.Error(out)
	}
	if runtime.GOOS != "linux" { // refused, as at startup
		if out := run("-allow-network", "10.8.0.0/24 if:y2none0", "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem"); !strings.Contains(out, "on Linux only") {
			t.Error(out)
		}
		return
	}
	// Here only the certificate is missing. The interface is not there either, which is no error
	out := run("-allow-network", "10.8.0.0/24 if:y2none0", "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem")
	if !strings.Contains(out, "/nonexistent/c.pem") || !strings.Contains(out, `"allowed": "10.8.0.0/24 if:y2none0"`) {
		t.Error(out)
	}
	// Next to Tailscale: that it is not there is no error either
	out = run("-listen", "100.64.255.254:18471", "-also-listen", "network", "-allow-network", "10.8.0.0/24 if:y2none0", "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem")
	if !strings.Contains(out, "/nonexistent/c.pem") || !strings.Contains(out, `"allowed": "10.8.0.0/24 if:y2none0"`) ||
		!strings.Contains(out, "does not have the address 100.64.255.254 now") {
		t.Error(out)
	}
}

// While the gateway runs, an address is used only if it is there and belongs to Tailscale
func TestTailnetAddr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses printf as a stand-in for the tailscale command")
	}
	old := tailscaleCmd
	defer func() { tailscaleCmd = old }()
	tailscaleCmd = []string{"printf", "100.64.1.2\n"}
	a := []net.IP{net.ParseIP("100.64.1.2")}
	for _, c := range []struct {
		name string
		ifs  []server.Interface
		ok   bool
	}{
		{"Tailscale's interface", []server.Interface{{Name: "tailscale0", Addrs: a}}, true},
		{"a LAN", []server.Interface{{Name: "eth0", Addrs: a}}, false},
		// `tailscale ip` tells the address while Tailscale is stopped, too
		{"another VPN", []server.Interface{{Name: "wg0", Addrs: a, Tunnel: true}, {Name: "tailscale0", Tunnel: true}}, false},
		{"none", nil, false},
	} {
		for _, listen := range []string{"tailscale:8443", "100.64.1.2:8443"} {
			ip, err := tailnetAddrIn(listen, func() ([]server.Interface, error) { return c.ifs, nil })()
			if (err == nil) != c.ok || c.ok && !ip.Equal(a[0]) || !c.ok && ip != nil {
				t.Errorf("%s, %s: %v %v", c.name, listen, ip, err)
			}
		}
	}
}

func TestTLSFiles(t *testing.T) {
	const c, k = tlscert.DefaultCert, tlscert.DefaultKey
	cases := []struct {
		name     string
		listen   string
		cert     string
		explicit bool
		want     string
	}{
		{"direct TLS (Tailscale address) uses the default certificate", "100.100.10.20:8443", c, false, c},
		{"an allowed network uses the default certificate", "network:8443", c, false, c},
		{"a Tailscale address that is not known yet uses the default certificate", "tailscale:8443", c, false, c},
		{"direct TLS with an explicit certificate", "100.100.10.20:8443", "/tmp/x.pem", true, "/tmp/x.pem"},
		{"local and serve setups are plain text", "127.0.0.1:8443", c, false, ""},
		{"loopback uses TLS when set explicitly", "127.0.0.1:18453", "/tmp/x.pem", true, "/tmp/x.pem"},
		{"an invalid listen address stays plain text (rejected by the startup check)", "0.0.0.0:8443", c, false, ""},
	}
	for _, tc := range cases {
		key := k
		if tc.explicit {
			key = "/tmp/k.pem"
		}
		gotC, gotK := tlsFiles(tc.listen, tc.cert, key, tc.explicit)
		if gotC != tc.want || (tc.want == "") != (gotK == "") {
			t.Errorf("%s: %q %q", tc.name, gotC, gotK)
		}
	}
}

func TestResolveTailscale(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses printf, true and false as stand-ins for the tailscale command")
	}
	old := tailscaleCmd
	defer func() { tailscaleCmd = old }()
	tailscaleCmd = []string{"printf", "100.64.1.2\n100.64.9.9\n"}
	cases := []struct {
		in       string
		withPort bool
		want     string
	}{
		{"tailscale:8443", true, "100.64.1.2:8443"},
		{"tailscale", false, "100.64.1.2"},
		{"127.0.0.1:8443", true, "127.0.0.1:8443"},
		{"", false, ""},
		{"100.64.0.5", false, "100.64.0.5"},
	}
	for _, c := range cases {
		got, err := resolveTailscale(c.in, c.withPort)
		if err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	tailscaleCmd = []string{"false"}
	if _, err := resolveTailscale("tailscale:8443", true); err == nil {
		t.Error("succeeded even though tailscale failed")
	}
	tailscaleCmd = []string{"true"}
	if _, err := resolveTailscale("tailscale", false); err == nil {
		t.Error("succeeded even without an address")
	}
}
