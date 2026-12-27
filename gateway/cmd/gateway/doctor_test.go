package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lang"
	"github.com/jyz002xyz/y2-remote/gateway/internal/lang/langtest"
	"github.com/jyz002xyz/y2-remote/gateway/internal/lannet"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

func TestCatalogComplete(t *testing.T) {
	langtest.Complete(t, catalogs, 50, []string{"T", "Tf", "sayOK", "sayWarn", "sayFail", "sayHint"}, []string{"doctor_say.go"})
}

type fakeNetwork struct{ err error }

func (fakeNetwork) String() string                    { return "192.168.1.0/24 nm:x" }
func (fakeNetwork) Range() netip.Prefix               { return netip.MustParsePrefix("192.168.1.0/24") }
func (fakeNetwork) Watch(context.Context, func(bool)) {}
func (f fakeNetwork) Check() (vpnnet.State, error) {
	return vpnnet.State{Index: 1, Addr: netip.MustParseAddr("192.168.1.7")}, f.err
}

func TestDoctor(t *testing.T) {
	ufw := filepath.Join(t.TempDir(), "ufw.conf")
	if err := os.WriteFile(ufw, []byte("# comment\nENABLED=yes\nLOGLEVEL=low\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var out bytes.Buffer
	run := func(mod func(*doctor), confErr error) (int, string) {
		out.Reset()
		d := &doctor{report: &report{Printer: lang.Printer{Lang: "en"}, w: &out}, now: now, icePort: 18544, ufwConf: "/nonexistent",
			plan: &server.Plan{Network: fakeNetwork{}, ListenPort: 18543, TLS: true, Origins: []string{"https://host1.example.net:8443"}},
			cert: &tls.Certificate{Leaf: &x509.Certificate{DNSNames: []string{"*.example.net"}, NotAfter: now.Add(60 * 24 * time.Hour)}},
			lookup: func(_ context.Context, h string) ([]string, error) {
				if h != "host1.example.net" {
					return nil, errors.New("unexpected name " + h)
				}
				return []string{"192.168.1.7"}, nil
			}}
		mod(d)
		return runDoctor(confErr, d), out.String()
	}
	for name, c := range map[string]struct {
		mod  func(*doctor)
		err  error
		code int
		want string
	}{
		"fine":          {func(*doctor) {}, nil, 0, "leads to this computer"},
		"settings":      {func(*doctor) {}, errors.New("bad value"), 1, "bad value"},
		"other network": {func(d *doctor) { d.plan.Network = fakeNetwork{lannet.ReasonRouterOther} }, nil, 1, "the router is another one"},
		"name": {func(d *doctor) {
			d.lookup = func(context.Context, string) ([]string, error) { return []string{"192.168.1.99"}, nil }
		}, nil, 1, "leads to 192.168.1.99, but the gateway listens on 192.168.1.7"},
		"no name": {func(d *doctor) {
			d.lookup = func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }
		}, nil, 1, "cannot be found"},
		"certificate name": {func(d *doctor) { d.cert.Leaf.DNSNames = []string{"other.example.org"} }, nil, 1, "is not for host1.example.net"},
		"expires soon":     {func(d *doctor) { d.cert.Leaf.NotAfter = now.Add(24 * time.Hour) }, nil, 0, "only until"},
		"firewall":         {func(d *doctor) { d.ufwConf = ufw }, nil, 0, "sudo ufw allow from 192.168.1.0/24 to 192.168.1.7 port 18544 proto udp"},
		"both, by Tailscale": {func(d *doctor) {
			d.plan.Tailnet, d.tailnet = true, func() (net.IP, error) { return net.ParseIP("100.64.0.7"), nil }
			d.lookup = func(context.Context, string) ([]string, error) { return []string{"100.64.0.7"}, nil }
		}, nil, 0, "leads to this computer"},
		"both, by the network": {func(d *doctor) {
			d.plan.Tailnet, d.tailnet = true, func() (net.IP, error) { return net.ParseIP("100.64.0.7"), nil }
		}, nil, 0, "leads to this computer"},
		"both, elsewhere": {func(d *doctor) {
			d.plan.Tailnet, d.tailnet = true, func() (net.IP, error) { return net.ParseIP("100.64.0.7"), nil }
			d.lookup = func(context.Context, string) ([]string, error) { return []string{"192.168.1.99"}, nil }
		}, nil, 1, "but the gateway listens on 192.168.1.7, 100.64.0.7"},
		"both, no Tailscale": {func(d *doctor) {
			d.plan.Tailnet, d.tailnet = true, func() (net.IP, error) { return nil, errors.New("stopped") }
		}, nil, 1, "cannot listen on Tailscale now: stopped"},
	} {
		code, got := run(c.mod, c.err)
		if code != c.code || !strings.Contains(got, c.want) {
			t.Errorf("%s: %d\n%s", name, code, got)
		}
	}
	// A port in use (on loopback, where it can be tried)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	_, got := run(func(d *doctor) {
		d.plan = &server.Plan{ListenIP: net.ParseIP("127.0.0.1"), ListenPort: port, Loopback: true, Origins: []string{"http://localhost:8443"}}
	}, nil)
	if !strings.Contains(got, "/tcp is in use") || !strings.Contains(got, "18544/udp is free") || strings.Contains(got, "leads to") {
		t.Error(got)
	}
}

// The reminder comes first, however the command ends
func TestDoctorReminder(t *testing.T) {
	t.Setenv("LC_ALL", "C.UTF-8")
	for _, args := range [][]string{{"doctor", "-config", "none"}, {"doctor", "-config", "/nonexistent/gateway.conf"}, {"doctor", "-config", "none", "extra"}} {
		out, _, _ := runMain(t, args...)
		if !strings.HasPrefix(string(out), "Before you show this output to others") {
			t.Errorf("%v: %s", args, out)
		}
	}
}

func TestNetworksOutput(t *testing.T) {
	cs := []lannet.Candidate{
		{Kind: lannet.KindWifi, Interface: "wlan0", Name: "Home\x1b[31m", Address: netip.MustParseAddr("192.168.1.7"), Line: "192.168.1.0/24 nm:x"},
		{Kind: lannet.KindWired, Interface: "eth0", Name: "Wired 1", Address: netip.MustParseAddr("10.0.0.7"), Line: "10.0.0.0/24 nm:y", Problem: lannet.ReasonNoRouter},
	}
	for l, private := range map[string]string{"en": "Before you show this output to others", "ja": "人に見せるときは"} {
		var b bytes.Buffer
		(&report{Printer: lang.Printer{Lang: l, Catalogs: catalogs}, w: &b}).networks(cs, true)
		s := b.String()
		if first, _, _ := strings.Cut(s, "\n"); !strings.Contains(first, private) || strings.Contains(s, "\x1b") || !strings.Contains(s, "\n  allow-network = 192.168.1.0/24 nm:x\n") || strings.Contains(s, "nm:y") {
			t.Errorf("%s:\n%s", l, s)
		}
	}
}
