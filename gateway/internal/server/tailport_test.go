package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

func bothConfig() Config {
	return Config{Listen: "tailscale:8443", AlsoListen: "network", ICEPort: 8444, RPID: ts, AllowHosts: []string{ts}, TLSCert: "c.pem", TLSKey: "k.pem",
		AllowNetwork: []string{"10.8.0.0/24 if:wg0"}}
}

func TestMakePlanBoth(t *testing.T) {
	for name, mod := range map[string]func(*Config){
		"by name":     func(*Config) {},
		"by address":  func(c *Config) { c.Listen = "100.64.0.1:8443" },
		"ICE by name": func(c *Config) { c.ICEIP = "tailscale" },
		"ICE address": func(c *Config) { c.Listen, c.ICEIP = "100.64.0.1:8443", "100.64.0.1" },
	} {
		c := bothConfig()
		mod(&c)
		p, err := MakePlan(c)
		if err != nil || p.Network == nil || !p.Tailnet || p.Loopback || p.ListenPort != 8443 || !p.PerSourceLimit() {
			t.Errorf("%s: %+v %v", name, p, err)
			continue
		}
		if len(p.Origins) != 1 || p.Origins[0] != "https://"+ts+":8443" {
			t.Errorf("%s: origins %v", name, p.Origins)
		}
		if p.checkOS("windows") == nil || p.checkOS("linux") != nil {
			t.Errorf("%s: wrong systems", name)
		}
	}
	for name, mod := range map[string]func(*Config){
		"another word":            func(c *Config) { c.AlsoListen = "tailscale" },
		"an address":              func(c *Config) { c.AlsoListen = "192.168.1.2:8443" },
		"no allow-network":        func(c *Config) { c.AllowNetwork = nil },
		"Tailscale twice":         func(c *Config) { c.AllowNetwork = []string{"100.64.0.0/16 if:tailscale0"} },
		"Tailscale's IPv6 twice":  func(c *Config) { c.AllowNetwork = []string{"fd7a:115c:a1e0::/64 if:tailscale0"} },
		"the network twice":       func(c *Config) { c.Listen = "network:8443" },
		"loopback":                func(c *Config) { c.Listen = "127.0.0.1:8443" },
		"another address":         func(c *Config) { c.Listen = "192.168.1.2:8443" },
		"every address":           func(c *Config) { c.Listen = "0.0.0.0:8443" },
		"no port":                 func(c *Config) { c.Listen = "tailscale" },
		"bad port":                func(c *Config) { c.Listen = "tailscale:0" },
		"no TLS":                  func(c *Config) { c.TLSCert, c.TLSKey = "", "" },
		"ICE elsewhere":           func(c *Config) { c.ICEIP = "127.0.0.1" },
		"ICE on the network only": func(c *Config) { c.ICEIP = "network" },
		"same port":               func(c *Config) { c.ICEPort = 8443 },
	} {
		c := bothConfig()
		mod(&c)
		if _, err := MakePlan(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The name is only for also-listen, as it is resolved before otherwise
	c := bothConfig()
	c.AlsoListen, c.AllowNetwork = "", nil
	if _, err := MakePlan(c); err == nil {
		t.Error("accepted without also-listen")
	}
}

// bothTest is a server that listens on two loopback addresses in place of Tailscale and the network.
type bothTest struct {
	*Server
	ip      atomic.Pointer[net.IP] // the Tailscale address (nil: none)
	port    string
	netErr  atomic.Pointer[error]         // why the network is not there
	hang    atomic.Pointer[chan struct{}] // the check of the network waits for it
	stopped chan struct{}
}

const tailTest, lanTest = "127.0.0.2", "127.0.0.3"

func newBothTest(t *testing.T) *bothTest {
	t.Helper()
	s := newTestServer(t, bothConfig())
	s.log = slog.New(slog.DiscardHandler)
	b := &bothTest{Server: s, stopped: make(chan struct{})}
	free, err := net.Listen("tcp4", tailTest+":0")
	if err != nil {
		t.Fatal(err)
	}
	_, b.port, _ = net.SplitHostPort(free.Addr().String())
	s.plan.ListenPort = free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	s.cfg.ICEPort = 0
	s.cfg.TailnetAddr = func() (net.IP, error) {
		if ip := b.ip.Load(); ip != nil {
			return *ip, nil
		}
		return nil, errors.New("Tailscale is stopped")
	}
	s.tail = s.newTailPort()
	s.tail.interval, s.tail.recheck = 5*time.Millisecond, 5*time.Millisecond
	g := s.newNetworkGate()
	s.gate = g
	g.interval, g.maxAge, g.watchChanges = 5*time.Millisecond, 500*time.Millisecond, nil
	g.check = func() (vpnnet.State, error) {
		if c := b.hang.Load(); c != nil {
			<-*c
		}
		if err := b.netErr.Load(); err != nil {
			return vpnnet.State{}, *err
		}
		return vpnnet.State{Index: 1, Addr: netip.MustParseAddr(lanTest)}, nil
	}
	g.open = func(st vpnnet.State) (func(string), error) {
		l, err := net.Listen("tcp4", net.JoinHostPort(lanTest, b.port))
		if err != nil {
			return nil, err
		}
		e, err := rtc.NewEngine(net.ParseIP(lanTest), 0)
		if err != nil {
			_ = l.Close()
			return nil, err
		}
		s.networkEngine().Store(e)
		go func() { _ = g.serve(l) }()
		return func(reason string) { s.closeNetwork(l, e, reason) }, nil
	}
	return b
}

func (b *bothTest) start(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, localAddr(r).String())
	})}
	b.gate.serve = srv.Serve
	go b.gate.run(ctx)
	go func() { defer close(b.stopped); b.runTailPort(ctx, srv.Serve) }()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		<-b.stopped
	})
}

func (b *bothTest) get(addr string) string {
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 2 * time.Second}
	r, err := c.Get("http://" + net.JoinHostPort(addr, b.port))
	if err != nil {
		return "closed"
	}
	defer r.Body.Close()
	x, _ := io.ReadAll(r.Body)
	return string(x)
}

func (b *bothTest) wait(t *testing.T, tail, network string) {
	t.Helper()
	for i := 0; ; i++ {
		i1 := b.Info()
		if i1.TailnetState == tail && i1.NetworkState == network {
			return
		}
		if i > 1000 {
			t.Fatalf("Tailscale %q, network %q; want %q, %q", i1.TailnetState, i1.NetworkState, tail, network)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func ptr[T any](v T) *T { return &v }

// Neither network depends on the other: Tailscale stays open whatever happens to the check of the other one, and the
// other one opens without Tailscale
func TestBothNetworksIndependent(t *testing.T) {
	b := newBothTest(t)
	b.start(t)
	b.wait(t, "no_tailscale_address", "open") // Tailscale is not up yet
	if x := b.get(lanTest); x != lanTest {
		t.Errorf("network without Tailscale: %q", x)
	}
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.wait(t, "open", "open")
	if x, y := b.get(tailTest), b.get(lanTest); x != tailTest || y != lanTest {
		t.Errorf("both: %q %q", x, y)
	}

	for _, r := range []error{vpnnet.ReasonMissing, vpnnet.ReasonUnknown, errors.New("slept")} {
		b.netErr.Store(&r)
		b.wait(t, "open", r.Error())
		if x, y := b.get(tailTest), b.get(lanTest); x != tailTest || y != "closed" {
			t.Errorf("%v: %q %q", r, x, y)
		}
		if b.engine.Load() == nil || b.lanEngine.Load() != nil {
			t.Errorf("%v: wrong engines", r)
		}
	}
	b.netErr.Store(nil)
	b.wait(t, "open", "open")

	// The network's check hangs: only the network closes
	hang := make(chan struct{})
	b.hang.Store(&hang)
	b.wait(t, "open", "check_overdue")
	if x, y := b.get(tailTest), b.get(lanTest); x != tailTest || y != "closed" {
		t.Errorf("overdue check: %q %q", x, y)
	}
	b.hang.Store(nil)
	close(hang)
	b.wait(t, "open", "open")

	// Tailscale stops: its port stays, as the address may come back at any time
	b.ip.Store(nil)
	time.Sleep(50 * time.Millisecond)
	if x := b.get(tailTest); x != tailTest || b.tail.status() != "open" {
		t.Errorf("Tailscale stopped: %q %s", x, b.tail.status())
	}
}

// The port moves only to an address that this machine has, once the old one is gone
func TestTailPortAddressChange(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	var gone atomic.Bool
	b.tail.present = func(ip net.IP) bool { return ip.String() != tailTest || !gone.Load() }
	b.start(t)
	b.wait(t, "open", "open")
	b.ip.Store(ptr(net.ParseIP("127.0.0.4").To4()))
	time.Sleep(50 * time.Millisecond)
	if x := b.get(tailTest); x != tailTest {
		t.Fatalf("moved while the address was there: %q", x)
	}
	gone.Store(true)
	for i := 0; b.get("127.0.0.4") != "127.0.0.4"; i++ {
		if i > 200 {
			t.Fatal("not listening on the new address")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if x := b.get(tailTest); x != "closed" {
		t.Errorf("still listening on the old address: %q", x)
	}
}

// The port of Tailscale is taken by another program: the network opens, and Tailscale once the port is free
func TestTailPortInUse(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	l, err := net.Listen("tcp4", net.JoinHostPort(tailTest, b.port))
	if err != nil {
		t.Fatal(err)
	}
	b.start(t)
	b.wait(t, "cannot_listen", "open")
	_ = l.Close()
	b.wait(t, "open", "open")
}

// Closing the network ends the sharing that came in there, and leaves the one over Tailscale alone
func TestBothNetworksSession(t *testing.T) {
	for _, x := range []struct {
		local string
		ends  bool
	}{{lanTest, true}, {tailTest, false}} {
		b := newBothTest(t)
		tail, err := rtc.NewEngine(net.ParseIP(tailTest), 0)
		if err != nil {
			t.Fatal(err)
		}
		defer tail.Close()
		lan, err := rtc.NewEngine(net.ParseIP(lanTest), 0)
		if err != nil {
			t.Fatal(err)
		}
		b.engine.Store(tail)
		b.lanEngine.Store(lan)
		l, err := net.Listen("tcp4", lanTest+":0")
		if err != nil {
			t.Fatal(err)
		}
		ss := newTestSession()
		ss.ctx, ss.cancel = context.WithCancel(t.Context())
		ss.local = netip.MustParseAddr(x.local)
		b.cur = ss
		if e := b.engineFor(ss); e == nil || !strings.HasPrefix(e.Addr(), x.local+":") {
			t.Errorf("%s: wrong engine", x.local)
		}
		b.closeNetwork(l, lan, "interface_missing")
		if ended := ss.ctx.Err() != nil; ended != x.ends || (ss.endReason != "") != x.ends {
			t.Errorf("%s: ended %v (%q)", x.local, ended, ss.endReason)
		}
		if (b.engineFor(ss) == nil) != x.ends || b.engine.Load() != tail {
			t.Errorf("%s: wrong engine after closing", x.local)
		}
	}
	// Without also-listen there is one engine, whatever address the client used (as with tailscale serve)
	s := newTestServer(t, base())
	if _, ok := s.sessionExtra(false)["two_networks"]; ok || newTestServer(t, bothConfig()).sessionExtra(false)["two_networks"] != true {
		t.Error("wrong two_networks")
	}
	e, err := rtc.NewEngine(net.ParseIP(tailTest), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s.engine.Store(e)
	if s.engineFor(&session{local: netip.MustParseAddr("127.0.0.1")}) != e {
		t.Error("no engine")
	}
}

func TestLocalAddr(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	if localAddr(r).IsValid() {
		t.Error("an address without a connection")
	}
	r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.Addr(&net.TCPAddr{IP: net.ParseIP("::ffff:10.8.0.1"), Port: 1})))
	if a := localAddr(r); a.String() != "10.8.0.1" {
		t.Error(a)
	}
}
