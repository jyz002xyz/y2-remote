package settings

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
)

var testDefaults = map[string]string{
	"listen": "127.0.0.1:8443", "ice-ip": "", "ice-port": "8444", "rp-id": "localhost", "rp-name": "y2-remote", "allow-host": "",
	"tls-cert": "/etc/y2-remote/tls/fullchain.pem", "tls-key": "/etc/y2-remote/tls/privkey.pem",
	"idle-timeout": "30m0s", "idle-warn": "1m0s", "host-layout": "us",
	"client-low-latency": "true", "client-cursor-local": "true", "client-hud-details": "false", "client-text-method": "ibus",
	"client-language":   "auto",
	"clipboard-to-host": "text,image,file", "clipboard-to-client": "text,image,file", "clipboard-max-text": "1MiB",
	"clipboard-max-image": "32MiB", "clipboard-max-file": "256MiB", "clipboard-max-files": "20", "clipboard-max-total": "1GiB",
	"clipboard-rate": "8MiB/s",
}

// fakeProber treats the addresses in busy as in use.
type fakeProber struct{ busy map[string]bool }

func (p fakeProber) TCP(a string) error {
	if p.busy["tcp "+a] {
		return errors.New("address already in use")
	}
	return nil
}
func (p fakeProber) UDP(a string) error {
	if p.busy["udp "+a] {
		return errors.New("address already in use")
	}
	return nil
}

type fakeInfo struct{ i server.Info }

func (f fakeInfo) Info() server.Info { return f.i }

type fakeApplier struct {
	mu   sync.Mutex
	last Live
	n    int
}

func (a *fakeApplier) ApplyLive(l Live) { a.mu.Lock(); a.last = l; a.n++; a.mu.Unlock() }

type auditRec struct {
	event  string
	fields map[string]any
}

type env struct {
	t        *testing.T
	dir      string
	file     string
	state    string
	m        *Manager
	audit    []auditRec
	restarts chan struct{}
	applier  *fakeApplier
	now      time.Time
	mu       sync.Mutex
}

func newEnv(t *testing.T, content string, mod func(*Options)) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), restarts: make(chan struct{}, 8), applier: &fakeApplier{}, now: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	e.file = filepath.Join(e.dir, "gateway.conf")
	e.state = filepath.Join(e.dir, "state")
	if content != "" {
		if err := os.WriteFile(e.file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	layers, err := readTestLayer(e.file)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{
		Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Trial: time.Minute,
		Now: e.clock,
		Audit: func(ev string, f map[string]any) {
			e.mu.Lock()
			e.audit = append(e.audit, auditRec{ev, f})
			e.mu.Unlock()
		},
		Prober:  fakeProber{},
		Restart: func() { e.restarts <- struct{}{} },
	}
	if mod != nil {
		mod(&opt)
	}
	e.m = New(opt)
	e.m.Attach(e.applier, fakeInfo{server.Info{Listen: "127.0.0.1:8443", ICE: "127.0.0.1:8444"}})
	return e
}

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *env) events() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, a := range e.audit {
		out = append(out, a.event)
	}
	return out
}

func (e *env) read() string {
	b, err := os.ReadFile(e.file)
	if err != nil {
		return "<none>"
	}
	return string(b)
}

func readTestLayer(path string) ([]Layer, error) {
	l := Layer{Source: SourceFile, Path: path, Values: map[string][]string{}}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		k = strings.TrimSpace(k)
		l.Values[k] = append(l.Values[k], strings.TrimSpace(v))
	}
	return []Layer{l}, nil
}

func ch(kv ...string) []admin.Change {
	var out []admin.Change
	for _, s := range kv {
		k, v, _ := strings.Cut(s, "=")
		out = append(out, admin.Change{Key: k, Value: v})
	}
	return out
}

func errorText(r admin.Result) string {
	var b []string
	for _, e := range r.Errors {
		b = append(b, e.Key+":"+e.Message)
	}
	return strings.Join(b, " | ")
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		changes []admin.Change
		wantErr string // empty means success
		restart bool
	}{
		{"live setting", ch("idle-timeout=10m"), "", false},
		{"restart setting", ch("ice-port=18444"), "", true},
		{"listen below 1024", ch("listen=127.0.0.1:80"), "below 1024", false},
		{"ICE below 1024", ch("ice-port=443"), "below 1024", false},
		{"listen and ICE are the same", ch("ice-port=8443"), "ICE", false},
		{"port out of range", ch("ice-port=70000"), "1 to 65535", false},
		{"neither loopback nor Tailscale", ch("listen=192.0.2.1:8443"), "", false},
		{"unknown setting", ch("foo=1"), "unknown setting", false},
		{"unmanaged setting", ch("cred-dir=/tmp/x"), "cannot be changed through the admin socket", false},
		{"same setting twice", ch("idle-warn=30s", "idle-warn=20s"), "twice", false},
		{"same value", ch("idle-timeout=30m"), "same as now", false},
		{"idle timeout too short", ch("idle-timeout=2s"), "0 (never disconnect)", false},
		{"keyboard layout", ch("host-layout=de"), "us, jp", false},
		{"boolean", ch("client-low-latency=maybe"), "true or false", false},
		{"relative path", ch("tls-cert=cert.pem"), "absolute path", false},
		{"allowed host in uppercase", ch("allow-host=Host.Example.net"), "", false},
		{"RP ID does not match allowed host", ch("rp-id=example.org", "allow-host=a.example.net"), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, "", nil)
			r := e.m.Validate(c.changes)
			if c.name == "neither loopback nor Tailscale" || c.name == "allowed host in uppercase" || c.name == "RP ID does not match allowed host" {
				if r.OK {
					t.Fatalf("accepted: %+v", r)
				}
				return
			}
			if c.wantErr == "" {
				if !r.OK {
					t.Fatalf("rejected: %s", errorText(r))
				}
				if r.Restart != c.restart {
					t.Fatalf("restart = %v, want %v", r.Restart, c.restart)
				}
				return
			}
			if r.OK || !strings.Contains(errorText(r), c.wantErr) {
				t.Fatalf("want error %q, got %q (ok=%v)", c.wantErr, errorText(r), r.OK)
			}
		})
	}
}

func TestValidatePortInUse(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.Prober = fakeProber{busy: map[string]bool{"tcp 127.0.0.1:18443": true, "udp 127.0.0.1:18444": true}}
	})
	if r := e.m.Validate(ch("listen=127.0.0.1:18443")); r.OK || !strings.Contains(errorText(r), "in use by another program") {
		t.Fatalf("a listen port in use was accepted: %+v", r)
	}
	if r := e.m.Validate(ch("ice-port=18444")); r.OK || !strings.Contains(errorText(r), "UDP") {
		t.Fatalf("an ICE port in use was accepted: %+v", r)
	}
	// The address currently in use (by ourselves) is not treated as busy: only the way the listen IP is written changes
	if r := e.m.Validate(ch("listen=127.0.0.1:8443", "idle-warn=30s")); !r.OK {
		t.Fatalf("our own address was judged busy: %s", errorText(r))
	}
}

// With also-listen, the settings can be changed over the other network while Tailscale is stopped
func TestValidateWithoutTailscale(t *testing.T) {
	conf := "listen = tailscale:8443\nrp-id = example.net\nallow-host = host1.example.net\n"
	stopped := func(v string, _ bool) (string, error) {
		if strings.HasPrefix(v, "tailscale") {
			return "", errors.New("Tailscale is stopped")
		}
		return v, nil
	}
	e := newEnv(t, conf, func(o *Options) {
		o.ResolveTailscale, o.AlsoListen, o.AllowNetwork = stopped, "network", []string{"10.8.0.0/24 if:wg0"}
	})
	for _, c := range []string{"clipboard-to-client=none", "idle-warn=30s", "ice-port=18444", "listen=tailscale:18443"} {
		if r := e.m.Validate(ch(c)); !r.OK {
			t.Errorf("%s: %s", c, errorText(r))
		}
	}
	for c, want := range map[string]string{"listen=127.0.0.1:8443": "requires listen on Tailscale", "listen=tailscale:443": "below 1024",
		"ice-port=8443": "must differ", "also-listen=network": "cannot be changed through the admin socket"} {
		if r := e.m.Validate(ch(c)); r.OK || !strings.Contains(errorText(r), want) {
			t.Errorf("%s: %q", c, errorText(r))
		}
	}
	// Once there is an address, the ports are tried on it
	e = newEnv(t, conf, func(o *Options) {
		o.ResolveTailscale = func(v string, _ bool) (string, error) { return strings.Replace(v, "tailscale", "127.0.0.1", 1), nil }
		o.AlsoListen, o.AllowNetwork = "network", []string{"10.8.0.0/24 if:wg0"}
		o.Prober = fakeProber{busy: map[string]bool{"tcp 127.0.0.1:18443": true, "udp 127.0.0.1:18444": true}}
	})
	for _, c := range []string{"listen=tailscale:18443", "ice-port=18444"} {
		if r := e.m.Validate(ch(c)); r.OK || !strings.Contains(errorText(r), "in use by another program") {
			t.Errorf("%s: %q", c, errorText(r))
		}
	}
	// The port that the gateway has itself is not one of another program, however it is written
	e = newEnv(t, conf, func(o *Options) {
		o.ResolveTailscale = func(v string, _ bool) (string, error) { return strings.Replace(v, "tailscale", "127.0.0.1", 1), nil }
		o.AlsoListen, o.AllowNetwork = "network", []string{"10.8.0.0/24 if:wg0"}
		o.Prober = fakeProber{busy: map[string]bool{"tcp 127.0.0.1:18443": true}}
	})
	e.m.Attach(e.applier, fakeInfo{server.Info{Listen: "tailscale:18443", ICE: "127.0.0.1:8444"}})
	if r := e.m.Validate(ch("listen=127.0.0.1:18443")); strings.Contains(errorText(r), "in use") {
		t.Errorf("its own port: %q", errorText(r))
	}
	// Without also-listen the gateway could not start
	e = newEnv(t, conf, func(o *Options) { o.ResolveTailscale = stopped })
	if r := e.m.Validate(ch("idle-warn=30s")); r.OK {
		t.Error("accepted without also-listen")
	}
}

func TestValidateRPIDWarning(t *testing.T) {
	e := newEnv(t, "", nil)
	r := e.m.Validate(ch("rp-id=localhost.localdomain"))
	// An RP ID other than localhost does not match the allowed Origin's host and is rejected. Check the warning with a
	// matching combination
	if r.OK {
		t.Fatalf("a mismatched RP ID was accepted")
	}
	e2 := newEnv(t, "listen = 100.100.10.20:8443\ntls-cert = /nonexistent/c.pem\ntls-key = /nonexistent/k.pem\n", func(o *Options) {
		o.LoadCert = func(string, string) error { return nil }
	})
	r = e2.m.Validate(ch("rp-id=example.net", "allow-host=host1.example.net"))
	if !r.OK {
		t.Fatalf("rejected: %s", errorText(r))
	}
	if len(r.Warnings) == 0 || !strings.Contains(strings.Join(r.Warnings, ""), "passkeys") {
		t.Fatalf("no passkey warning: %v", r.Warnings)
	}
}

func TestValidateCertRequiredOffLoopback(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.LoadCert = func(c, k string) error { return errors.New("cannot read certificate") }
	})
	r := e.m.Validate(ch("listen=100.100.10.20:8443", "rp-id=example.net", "allow-host=host1.example.net"))
	if r.OK || !strings.Contains(errorText(r), "cannot read certificate") {
		t.Fatalf("accepted with an unreadable certificate: %+v", r)
	}
}

// With helper-trust = low the gateway does not start without host-layout, so it cannot be removed
func TestHelperTrustNeedsLayout(t *testing.T) {
	for _, trust := range []string{"normal", "low"} {
		e := newEnv(t, "helper-trust = "+trust+"\nhost-layout = jp\n", func(o *Options) { o.HelperTrust = trust })
		if r := e.m.Validate(ch("host-layout=us")); !r.OK {
			t.Errorf("%s: %s", trust, errorText(r))
		}
		r := e.m.Validate([]admin.Change{{Key: "host-layout", Reset: true}})
		if r.OK != (trust == "normal") || !r.OK && !strings.Contains(errorText(r), "requires host-layout") {
			t.Errorf("%s, removed: %v %s", trust, r.OK, errorText(r))
		}
	}
}

// Which network the gateway listens on is decided in the file or by flags only; other settings can still be changed
func TestAllowedNetwork(t *testing.T) {
	const conf = "listen = network:8443\nallow-network = 10.8.0.0/24 if:wg0\nrp-id = example.net\nallow-host = host1.example.net\n"
	e := newEnv(t, conf, func(o *Options) {
		o.AllowNetwork = []string{"10.8.0.0/24 if:wg0"}
		o.LoadCert = func(c, k string) error { return nil }
	})
	for _, c := range []string{"ice-port=18444", "allow-host=host2.example.net", "idle-timeout=10m"} {
		if r := e.m.Validate(ch(c)); !r.OK {
			t.Errorf("%s: %s", c, errorText(r))
		}
	}
	for _, c := range []string{"allow-network=10.9.0.0/24 if:wg0", "listen=network:9443", "ice-ip=network", "ice-port=8443", "ice-ip=127.0.0.1", "rp-id=localhost"} {
		if r := e.m.Validate(ch(c)); r.OK {
			t.Errorf("%s: accepted", c)
		}
	}
	// Not from the default setup either
	if r := newEnv(t, "", nil).m.Validate(ch("listen=network:8443", "rp-id=example.net", "allow-host=host1.example.net")); r.OK {
		t.Error("listen=network accepted")
	}
}

func TestLockedAndNotWritable(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.Layers = append(o.Layers, Layer{Source: SourceCommandLine, Values: map[string][]string{"ice-port": {"9000"}}})
	})
	resp := e.m.Set(ch("ice-port=18444"), true, "test")
	if resp.Code != "locked" {
		t.Fatalf("a command-line setting was rewritten: %+v", resp)
	}
	e2 := newEnv(t, "", func(o *Options) { o.WritePath = ""; o.Layers = nil })
	resp = e2.m.Set(ch("idle-timeout=10m"), true, "test")
	if resp.Code != "not_writable" {
		t.Fatalf("rewritten with -config none: %+v", resp)
	}
}

func TestSetLive(t *testing.T) {
	e := newEnv(t, "# comment\nidle-timeout = 20m\nhost-layout = us\n", nil)
	resp := e.m.Set(ch("idle-timeout=10m", "host-layout=jp", "client-low-latency=false"), false, "y2-remotectl")
	if resp.Error != "" {
		t.Fatalf("rejected: %+v", resp)
	}
	if resp.After != nil {
		t.Fatalf("a live change requested a restart")
	}
	got := e.read()
	want := "# comment\nidle-timeout = 10m0s\nhost-layout = jp\nclient-low-latency = false\n"
	if got != want {
		t.Fatalf("settings file:\n%s\nwant:\n%s", got, want)
	}
	if st, _ := os.Stat(e.file); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 { // Windows: DACLs (ipc/safefile)
		t.Fatalf("permissions %v", st.Mode().Perm())
	}
	l := e.applier.last
	if l.IdleTimeout != 10*time.Minute || l.HostLayout != "jp" || l.Client.LowLatency {
		t.Fatalf("not applied: %+v", l)
	}
	if ev := e.events(); len(ev) != 1 || ev[0] != "settings_change" {
		t.Fatalf("audit log %v", ev)
	}
	cs := e.audit[0].fields["changes"].([]admin.ValueChange)
	if len(cs) != 3 || cs[0].Key != "idle-timeout" || cs[0].Old != "20m0s" || cs[0].New != "10m0s" {
		t.Fatalf("audit log changes %+v", cs)
	}
	if e.audit[0].fields["by"] != "y2-remotectl" {
		t.Fatalf("by %v", e.audit[0].fields["by"])
	}
	// Reset to the default: the line is removed
	if resp := e.m.Set([]admin.Change{{Key: "host-layout", Reset: true}}, false, "t"); resp.Error != "" {
		t.Fatal(resp.Error)
	}
	if strings.Contains(e.read(), "host-layout") {
		t.Fatalf("the line was not removed:\n%s", e.read())
	}
}

func TestSetRestartRequiresConfirm(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	resp := e.m.Set(ch("ice-port=18444"), false, "t")
	if resp.Code != "restart_required" {
		t.Fatalf("code %q", resp.Code)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("the file was written")
	}
	if p, _ := LoadPending(e.state); p != nil {
		t.Fatalf("a pending change remained")
	}
}

// restartFlow changes a restart setting and rebuilds the Manager to simulate the new process.
func restartFlow(t *testing.T, e *env) *Manager {
	t.Helper()
	resp := e.m.Set(ch("ice-port=18444"), true, "y2-remotectl")
	if resp.Error != "" || resp.After == nil {
		t.Fatalf("no restart requested: %+v", resp)
	}
	if !strings.Contains(e.read(), "ice-port = 18444") {
		t.Fatalf("not written: %s", e.read())
	}
	p, err := LoadPending(e.state)
	if err != nil || p == nil || p.Phase != PhaseApplying || p.Backup != "ice-port = 8444\n" {
		t.Fatalf("pending %+v %v", p, err)
	}
	if r := e.m.Set(ch("idle-timeout=10m"), false, "t"); r.Code != "busy" {
		t.Fatalf("a change during the pending period was not refused: %+v", r)
	}
	// The process after the restart
	layers, _ := readTestLayer(e.file)
	m2 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
		Audit: func(ev string, f map[string]any) {
			e.mu.Lock()
			e.audit = append(e.audit, auditRec{ev, f})
			e.mu.Unlock()
		},
		Prober:  fakeProber{},
		Restart: func() { e.restarts <- struct{}{} }})
	if a := m2.Begin(); a != StartNormal {
		t.Fatalf("Begin %v", a)
	}
	return m2
}

func TestTrialConfirm(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	tr := m2.Trial()
	if tr == nil || tr.Phase != PhaseTrial || tr.RemainingMS != 60000 {
		t.Fatalf("pending %+v", tr)
	}
	if _, ok := m2.TrialDeadline(); !ok {
		t.Fatal("no deadline")
	}
	if err := m2.Confirm("client"); err != nil {
		t.Fatal(err)
	}
	if p, _ := LoadPending(e.state); p != nil {
		t.Fatal("a pending change remained")
	}
	if !strings.Contains(e.read(), "ice-port = 18444") {
		t.Fatal("the confirmed setting disappeared")
	}
	if l := LoadLast(e.state); l == nil || l.Result != "confirmed" || l.By != "client" {
		t.Fatalf("last %+v", l)
	}
	if err := m2.Confirm("client"); !errors.Is(err, ErrNoTrial) {
		t.Fatalf("second confirm %v", err)
	}
	ev := strings.Join(e.events(), ",")
	if ev != "settings_change,settings_trial,settings_confirm" {
		t.Fatalf("audit log %s", ev)
	}
}

func TestTrialRevert(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	resp := m2.Handle(admin.Request{Cmd: "config_revert", By: "y2-remote-settings"})
	if resp.Error != "" || resp.After == nil {
		t.Fatalf("revert %+v", resp)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Result != "reverted" || l.Reason != ReasonRequest {
		t.Fatalf("last %+v", l)
	}
	if r := m2.Handle(admin.Request{Cmd: "config_confirm"}); r.Code != "no_trial" {
		t.Fatalf("confirm after revert %+v", r)
	}
}

func TestTrialTimeout(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.opt.Trial = 50 * time.Millisecond
	// The deadline comes from the Pending's TrialSeconds (1 minute). Advance the clock, then run the expiry handler
	m2.Listening()
	e.advance(59 * time.Second)
	m2.expire()
	if e.read() != "ice-port = 18444\n" {
		t.Fatal("reverted before the deadline")
	}
	e.advance(2 * time.Second)
	m2.expire()
	select {
	case <-e.restarts:
	case <-time.After(2 * time.Second):
		t.Fatal("no restart requested")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Reason != ReasonTimeout {
		t.Fatalf("last %+v", l)
	}
}

func TestTrialTimerFires(t *testing.T) {
	// Check that the deadline fires with a real timer (short deadline)
	e := newEnv(t, "ice-port = 8444\n", func(o *Options) { o.Now = time.Now })
	resp := e.m.Set(ch("ice-port=18444"), true, "t")
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	p, _ := LoadPending(e.state)
	p.TrialSeconds = 0
	_ = savePending(e.state, p)
	layers, _ := readTestLayer(e.file)
	m2 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Now: time.Now, Prober: fakeProber{},
		Restart: func() { e.restarts <- struct{}{} }})
	m2.Begin()
	m2.Listening()
	select {
	case <-e.restarts:
	case <-time.After(3 * time.Second):
		t.Fatal("the deadline did not fire")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}
}

func TestStartFailedReverts(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	if !m2.StartFailed(errors.New("listen tcp: address already in use")) {
		t.Fatal("not reverted although a change is pending")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Reason != ReasonStartFailed || !strings.Contains(l.Error, "already in use") {
		t.Fatalf("last %+v", l)
	}
	last := e.audit[len(e.audit)-1]
	if last.event != "settings_revert" || last.fields["reason"] != ReasonStartFailed {
		t.Fatalf("audit log %+v", last)
	}
	// Does nothing when nothing is pending
	if m2.StartFailed(errors.New("x")) {
		t.Fatal("true although nothing is pending")
	}
}

// While the settings file cannot be restored, the gateway does not restart (that would repeat without an end) and
// tries again
func TestRevertFailureIsRetried(t *testing.T) {
	defer func(d time.Duration) { revertRetry = d }(revertRetry)
	revertRetry = 20 * time.Millisecond
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	if err := os.Remove(e.file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.file, 0o700); err != nil { // in the way
		t.Fatal(err)
	}
	if m2.StartFailed(errors.New("x")) {
		t.Fatal("asked to restart although nothing was restored")
	}
	if err := m2.Revert("t"); err == nil || errors.Is(err, ErrNoTrial) {
		t.Fatalf("Revert: %v", err)
	}
	if tr := m2.Status().Trial; !m2.RevertFailed() || tr == nil || !tr.RevertFailed {
		t.Fatalf("the failure is not shown: %+v", tr)
	}
	e.advance(2 * time.Minute)
	m3 := New(Options{Defaults: testDefaults, WritePath: e.file, StateDir: e.state, Now: e.clock, Prober: fakeProber{},
		Restart: func() { t.Error("m3 restarted") }})
	if a := m3.Begin(); a != StartNormal {
		t.Fatalf("Begin %v", a)
	}
	m2.expire()
	select {
	case <-e.restarts:
		t.Fatal("restart requested although nothing was restored")
	case <-time.After(100 * time.Millisecond):
	}
	if err := os.Remove(e.file); err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.restarts:
	case <-time.After(3 * time.Second):
		t.Fatal("not tried again")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}
	if m2.RevertFailed() {
		t.Fatal("the failure is still shown after the restore")
	}
	// One line for all the attempts of a gateway
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, a := range e.audit {
		if a.event == "settings_revert_failed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d settings_revert_failed records, want 1", n)
	}
}

// The previous settings were written back but the pending state could not be removed: "keep" still keeps the new ones
func TestConfirmAfterHalfRevert(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	tried := e.read()
	pending, err := os.ReadFile(pendingPath(e.state))
	if err != nil {
		t.Fatal(err)
	}
	// A directory that is not empty cannot be removed
	block := filepath.Join(pendingPath(e.state), "x")
	if err := errors.Join(os.Remove(pendingPath(e.state)), os.MkdirAll(block, 0o700)); err != nil {
		t.Fatal(err)
	}
	for range 2 { // also when tried again
		if err := m2.Revert("t"); err == nil || !m2.RevertFailed() {
			t.Fatalf("Revert: %v", err)
		}
		if got := e.read(); got != "ice-port = 8444\n" {
			t.Fatalf("not written back: %q", got)
		}
	}
	if err := errors.Join(os.RemoveAll(pendingPath(e.state)), os.WriteFile(pendingPath(e.state), pending, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := m2.Confirm("t"); err != nil {
		t.Fatal(err)
	}
	if got := e.read(); got != tried || got == "ice-port = 8444\n" {
		t.Fatalf("the file after confirming: %q, want %q", got, tried)
	}
	if m2.Status().Trial != nil {
		t.Fatal("still pending")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, a := range e.audit {
		if a.event == "settings_revert_failed" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d settings_revert_failed records, want 1", n)
	}
}

// A revert that restored the file but could not remove the pending state, followed by a restart: the gateway runs with
// the previous settings, so there is nothing left to confirm
func TestBeginAfterHalfRevert(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	if err := os.WriteFile(e.file, []byte("ice-port = 8444\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	layers, err := readTestLayer(e.file)
	if err != nil {
		t.Fatal(err)
	}
	m3 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
		Audit: func(ev string, f map[string]any) {
			e.mu.Lock()
			e.audit = append(e.audit, auditRec{ev, f})
			e.mu.Unlock()
		}})
	if a := m3.Begin(); a != StartNormal {
		t.Fatalf("Begin: %v", a)
	}
	m3.Listening()
	if err := m3.Confirm("t"); !errors.Is(err, ErrNoTrial) {
		t.Fatalf("Confirm: %v", err)
	}
	if p, err := LoadPending(e.state); p != nil || err != nil {
		t.Fatalf("pending %+v %v", p, err)
	}
	if l := LoadLast(e.state); l == nil || l.Result != "reverted" || l.Reason != ReasonUnfinished {
		t.Fatalf("last %+v", l)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	last := e.audit[len(e.audit)-1]
	if last.event != "settings_revert" {
		t.Fatalf("the last record is %q", last.event)
	}
}

// As above, and the state cannot be removed at the start and at the next try either: confirming never says that the new
// settings were kept, and nothing restarts for it
func TestHalfRevertStaysHalf(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs file permissions that apply to this user")
	}
	defer func(d time.Duration) { revertRetry = d }(revertRetry)
	revertRetry = time.Hour
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	if err := os.WriteFile(e.file, []byte("ice-port = 8444\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.state, 0o700) })
	if err := os.Chmod(e.state, 0o500); err != nil {
		t.Fatal(err)
	}
	m3 := New(Options{Defaults: testDefaults, WritePath: e.file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
		Restart: func() { t.Error("restarted") }})
	if a := m3.Begin(); a != StartNormal || !m3.RevertFailed() {
		t.Fatalf("Begin: %v, failed %v", a, m3.RevertFailed())
	}
	e.advance(2 * time.Minute)
	m3.expire()
	if err := m3.Confirm("t"); err == nil || errors.Is(err, ErrNoTrial) || !strings.Contains(err.Error(), "previous settings are in use") {
		t.Fatalf("Confirm: %v", err)
	}
	if err := os.Chmod(e.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := m3.Confirm("t"); !errors.Is(err, ErrNoTrial) {
		t.Fatalf("Confirm: %v", err)
	}
	if l := LoadLast(e.state); l == nil || l.Result != "reverted" || m3.Trial() != nil || m3.Edited() {
		t.Fatalf("last %+v, trial %v, edited %v", l, m3.Trial(), m3.Edited())
	}
	if got := e.read(); got != "ice-port = 8444\n" {
		t.Fatalf("the file: %q", got)
	}
}

// Somebody writes the previous settings back by hand and then confirms: this process goes on with the new ones, and the
// record says so
func TestConfirmAfterRestoreByHand(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	if err := os.WriteFile(e.file, []byte("ice-port = 8444\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m2.Confirm("t"); !errors.Is(err, ErrEdited) {
		t.Fatalf("Confirm: %v", err)
	}
	if l := LoadLast(e.state); l == nil || l.Result != ResultEdited || !m2.Edited() || m2.Trial() != nil {
		t.Fatalf("last %+v, edited %v, trial %v", l, m2.Edited(), m2.Trial())
	}
	if got := e.read(); got != "ice-port = 8444\n" {
		t.Fatalf("the file: %q", got)
	}
}

// Confirming after a revert that got halfway does not write over a file that was edited meanwhile
func TestConfirmAfterHalfRevertLeavesEditedFile(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	m2.tried = []byte(e.read()) // what a revert that got halfway leaves
	const edited = "ice-port = 8444\n# mine\n"
	if err := os.WriteFile(e.file, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m2.Confirm("t"); !errors.Is(err, ErrEdited) {
		t.Fatalf("Confirm: %v", err)
	}
	if got := e.read(); got != edited {
		t.Fatalf("the edited file became %q", got)
	}
	if m2.Trial() != nil || !m2.Edited() {
		t.Fatalf("trial %v, edited %v", m2.Trial(), m2.Edited())
	}
}

// Another gateway with the same state directory does not overwrite the pending state
func TestSetKeepsForeignPending(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	restartFlow(t, e)
	file := filepath.Join(e.dir, "other.conf")
	if err := os.WriteFile(file, []byte("ice-port = 8444\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	layers, err := readTestLayer(file)
	if err != nil {
		t.Fatal(err)
	}
	other := New(Options{Defaults: testDefaults, Layers: layers, WritePath: file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
		Audit: func(string, map[string]any) {}, Prober: fakeProber{}, Restart: func() {}})
	other.Attach(e.applier, fakeInfo{server.Info{Listen: "127.0.0.1:8443", ICE: "127.0.0.1:8444"}})
	other.Begin()
	if r := other.Set(ch("ice-port=18445"), true, "t"); r.Code != "busy" {
		t.Fatalf("not refused: %+v", r)
	}
	if p, _ := LoadPending(e.state); p == nil || p.File != e.file {
		t.Fatalf("pending: %+v", p)
	}
}

func TestBeginExpiredAndForeign(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	// The process died and was started after the deadline
	e.advance(2 * time.Minute)
	layers, _ := readTestLayer(e.file)
	m3 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Now: e.clock, Prober: fakeProber{}})
	if a := m3.Begin(); a != StartRestart {
		t.Fatalf("Begin %v", a)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("not restored: %s", e.read())
	}

	// A pending change to another settings file is left untouched
	e2 := newEnv(t, "ice-port = 8444\n", nil)
	restartFlow(t, e2)
	other := New(Options{Defaults: testDefaults, WritePath: filepath.Join(e2.dir, "other.conf"), StateDir: e2.state, Now: e2.clock})
	if a := other.Begin(); a != StartNormal || other.StartFailed(errors.New("x")) {
		t.Fatal("touched a pending change to another settings file")
	}
	if p, _ := LoadPending(e2.state); p == nil {
		t.Fatal("the pending change disappeared")
	}
}

// A settings file that was edited after the change is never overwritten or removed, on any of the ways back
func TestEditedFileIsLeft(t *testing.T) {
	const edited = "ice-port = 9000\n# mine\n"
	for _, old := range []string{"ice-port = 8444\n", ""} {
		for name, back := range map[string]func(*testing.T, *env, *Manager){
			"timeout": func(t *testing.T, e *env, m *Manager) { e.advance(2 * time.Minute); m.expire() },
			"start failed": func(t *testing.T, e *env, m *Manager) {
				if m.StartFailed(errors.New("x")) {
					t.Fatal("asked to restart")
				}
			},
			"request": func(t *testing.T, e *env, m *Manager) {
				if err := m.Revert("t"); !errors.Is(err, ErrEdited) {
					t.Fatalf("Revert: %v", err)
				}
			},
			"next start": func(t *testing.T, e *env, _ *Manager) {
				e.advance(2 * time.Minute)
				m := New(Options{Defaults: testDefaults, WritePath: e.file, StateDir: e.state, Now: e.clock, Prober: fakeProber{}})
				if a := m.Begin(); a != StartNormal || m.Trial() != nil || m.Edited() || m.StartFailed(errors.New("x")) {
					t.Fatalf("Begin %v, trial %v", a, m.Trial())
				}
			},
			"recover": func(t *testing.T, e *env, _ *Manager) {
				if _, err := Recover(e.state, e.file, e.clock()); !errors.Is(err, ErrEdited) {
					t.Fatalf("Recover: %v", err)
				}
			},
		} {
			t.Run(name, func(t *testing.T) {
				e := newEnv(t, old, nil)
				if resp := e.m.Set(ch("ice-port=18444"), true, "t"); resp.Error != "" {
					t.Fatal(resp.Error)
				}
				m := New(Options{Defaults: testDefaults, WritePath: e.file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
					Prober: fakeProber{}, Restart: func() { e.restarts <- struct{}{} }})
				m.Begin()
				m.Listening()
				if m.Trial() == nil {
					t.Fatal("nothing is pending")
				}
				if err := os.WriteFile(e.file, []byte(edited), 0o600); err != nil {
					t.Fatal(err)
				}
				back(t, e, m)
				// The gateway that runs goes on with the change, and says so
				if want := name != "next start" && name != "recover"; m.Edited() != want {
					t.Fatalf("Edited: %v, want %v", m.Edited(), want)
				}
				if got := e.read(); got != edited {
					t.Fatalf("the edited file became %q", got)
				}
				if p, err := LoadPending(e.state); p != nil || err != nil {
					t.Fatalf("still pending: %+v %v", p, err)
				}
				if l := LoadLast(e.state); l == nil || l.Result != ResultEdited {
					t.Fatalf("last %+v", l)
				}
				select {
				case <-e.restarts:
					t.Fatal("restarted")
				case <-time.After(20 * time.Millisecond):
				}
			})
		}
	}
}

// The state of a version that did not record what it wrote is reverted as before
func TestRevertWithoutDigest(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	m2.pending.Written = ""
	if err := os.WriteFile(e.file, []byte("ice-port = 9000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m2.Revert("t"); err != nil || e.read() != "ice-port = 8444\n" {
		t.Fatalf("Revert: %v, %q", err, e.read())
	}
}

func TestRecover(t *testing.T) {
	e := newEnv(t, "", nil)
	if resp := e.m.Set(ch("ice-port=18444"), true, "t"); resp.Error != "" {
		t.Fatal(resp.Error)
	}
	// Refused while a gateway holds the state directory, and for another settings file; nothing changes then
	held, err := Hold(e.state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Recover(e.state, e.file, time.Now()); !errors.Is(err, ErrInUse) {
		t.Fatalf("while in use: %v", err)
	}
	held.Close()
	if _, err := Recover(e.state, filepath.Join(e.dir, "other.conf"), time.Now()); !errors.Is(err, ErrOtherFile) {
		t.Fatalf("another settings file: %v", err)
	}
	if _, err := os.Stat(e.file); err != nil {
		t.Fatalf("a refused recover changed the settings file: %v", err)
	}
	p, err := Recover(e.state, e.file, time.Now())
	if err != nil || p == nil {
		t.Fatalf("recover %v %v", p, err)
	}
	if _, err := os.Stat(e.file); !os.IsNotExist(err) {
		t.Fatal("a settings file that did not exist before remained")
	}
	if p, _ := Recover(e.state, e.file, time.Now()); p != nil {
		t.Fatal("reverted a second time")
	}
}

func TestRPNameRejectsInvisible(t *testing.T) {
	for _, v := range []string{"a\u202eb", "a\u200bb", "a\u2028b", "a\u2029b", "\ufeffa", "a\U000e0041"} {
		if _, err := normRPName(v); err == nil {
			t.Errorf("%q is accepted", v)
		}
	}
	for _, v := range []string{"y2-remote", "自宅の PC", "café ☕"} {
		if _, err := normRPName(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestItemsAndStatus(t *testing.T) {
	e := newEnv(t, "allow-host = a.example.net\nallow-host = b.example.net\n", func(o *Options) {
		o.Layers = append(o.Layers, Layer{Source: SourceCommandLine, Values: map[string][]string{"rp-name": {"x"}}})
	})
	got := map[string]admin.Item{}
	for _, it := range e.m.Items() {
		got[it.Key] = it
	}
	if len(got) != len(items) {
		t.Fatalf("number of settings %d", len(got))
	}
	if a := got["allow-host"]; a.Value != "a.example.net,b.example.net" || a.Source != SourceFile {
		t.Fatalf("allow-host %+v", a)
	}
	if r := got["rp-name"]; !r.Locked || r.Value != "x" || r.Source != SourceCommandLine {
		t.Fatalf("rp-name %+v", r)
	}
	if l := got["listen"]; l.Source != SourceDefault || !l.Restart || l.Kind != KindServer {
		t.Fatalf("listen %+v", l)
	}
	if c := got["client-text-method"]; c.Kind != KindClient || len(c.Choices) != 2 || c.Restart {
		t.Fatalf("client-text-method %+v", c)
	}
	st := e.m.Status()
	if st.ConfigFile != e.file || !st.Writable || st.Trial != nil || st.TrialPeriod != 60 {
		t.Fatalf("status %+v", st)
	}
}

func TestAuditOmitsSecrets(t *testing.T) {
	// Secret settings leave no value behind (there are none at the moment, so one is marked temporarily for the test)
	it := itemByKey["rp-name"]
	it.secret = true
	defer func() { it.secret = false }()
	e := newEnv(t, "", nil)
	resp := e.m.Set(ch("rp-name=SECRETVALUE"), true, "t")
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	for _, a := range e.audit {
		for _, c := range a.fields["changes"].([]admin.ValueChange) {
			if strings.Contains(c.Old+c.New, "SECRETVALUE") {
				t.Fatalf("a secret value was left in the audit log: %+v", c)
			}
		}
	}
	if strings.Contains(resp.Result.Changes[0].New, "SECRETVALUE") {
		t.Fatal("a secret value got into the response")
	}
}
