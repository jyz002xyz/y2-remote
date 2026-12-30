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
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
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
		if p.CheckOS("windows") == nil || p.CheckOS("linux") != nil {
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
	foreign atomic.Pointer[string]        // the interface of another network that has the Tailscale address
	stopped chan struct{}
	log     string // the audit log
}

const tailTest, lanTest = "127.0.0.2", "127.0.0.3"

// needLoopbacks skips the test on macOS, where only 127.0.0.1 of the loopback network is configured (also-listen is refused
// there anyway). Everywhere else a missing address is a failure, so that these tests cannot disappear unnoticed.
func needLoopbacks(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp4", tailTest+":0")
	if err == nil {
		_ = l.Close()
		return
	}
	if runtime.GOOS == "darwin" {
		t.Skip("macOS has no second loopback address:", err)
	}
	t.Fatal(err)
}

func newBothTest(t *testing.T) *bothTest {
	t.Helper()
	needLoopbacks(t)
	s := newTestServer(t, bothConfig())
	s.log = slog.New(slog.DiscardHandler)
	b := &bothTest{Server: s, stopped: make(chan struct{}), log: filepath.Join(t.TempDir(), "audit.log")}
	a, err := audit.Open(b.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	s.audit = a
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
	s.tail.foreign = func(net.IP) string {
		if x := b.foreign.Load(); x != nil {
			return *x
		}
		return ""
	}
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
	g.listen = func(vpnnet.State) (net.Listener, *rtc.Engine, error) {
		l, err := net.Listen("tcp4", net.JoinHostPort(lanTest, b.port))
		if err != nil {
			return nil, nil, err
		}
		e, err := rtc.NewEngine(net.ParseIP(lanTest), 0)
		if err != nil {
			_ = l.Close()
			return nil, nil, err
		}
		return netutil.CloseWithConns(l), e, nil
	}
	return b
}

func (b *bothTest) start(t *testing.T) {
	b.startWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, localAddr(r).String())
	}))
}

func (b *bothTest) startWith(t *testing.T, h http.Handler) {
	ctx, cancel := context.WithCancel(t.Context())
	limit := newConnLimit(maxConns, maxConnsPerSource, b.Server.log)
	srv := &http.Server{Handler: h, ConnState: limit.connState, ReadHeaderTimeout: time.Minute}
	go func() {
		defer close(b.stopped)
		b.serveNetworks(ctx, func(c *connLimit) func(net.Listener) error {
			return func(l net.Listener) error { return srv.Serve(c.wrap(l)) }
		}, limit)
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Close()
		<-b.stopped
		for _, e := range b.engines() {
			e.Close()
		}
	})
}

// audited returns how often the audit log has the event.
func (b *bothTest) audited(t *testing.T, event string) int {
	t.Helper()
	x, err := os.ReadFile(b.log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(x), `"`+event+`"`)
}

// connect opens a connection and sends nothing.
func (b *bothTest) connect(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp4", net.JoinHostPort(addr, b.port))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// closed reports whether the other end closes c within a while.
func closed(c net.Conn, within time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(within))
	_, err := c.Read(make([]byte, 1))
	return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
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

// A new address that this machine does not have yet is no reason to give up the old one
func TestTailPortNewAddressMissing(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.tail.present = func(net.IP) bool { return false }
	b.start(t)
	b.wait(t, "open", "open")
	b.ip.Store(ptr(net.ParseIP("127.0.0.4").To4()))
	time.Sleep(50 * time.Millisecond)
	if x := b.get(tailTest); x != tailTest || b.audited(t, "tailscale_closed") != 0 {
		t.Errorf("moved to an address that is not there: %q", x)
	}
}

// While Tailscale is stopped, its address appears in another network: the port closes with everything that came in, and
// opens again when Tailscale has the address
func TestTailPortForeignAddress(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.start(t)
	b.wait(t, "open", "open")
	c, other := b.connect(t, tailTest), b.connect(t, lanTest)
	time.Sleep(50 * time.Millisecond) // until they are accepted
	ss := newTestSession()
	ss.ctx, ss.cancel = context.WithCancel(t.Context())
	ss.local = netip.MustParseAddr(tailTest)
	b.mu.Lock()
	b.cur = ss
	b.mu.Unlock()

	b.ip.Store(nil) // the address does not belong to Tailscale, so it is not found either
	b.foreign.Store(ptr("eth0"))
	b.wait(t, "no_tailscale_address", "open")
	if x, y := b.get(tailTest), b.get(lanTest); x != "closed" || y != lanTest {
		t.Errorf("%q %q", x, y)
	}
	if !closed(c, 2*time.Second) || closed(other, 50*time.Millisecond) {
		t.Error("wrong connections closed")
	}
	if !ss.ended() || ss.ctx.Err() == nil {
		t.Error("the sharing over it goes on")
	}
	if b.audited(t, "tailscale_open") != 1 || b.audited(t, "tailscale_closed") != 1 || b.audited(t, "not_tailscale") != 1 {
		t.Error("not in the audit log")
	}
	b.foreign.Store(nil)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.wait(t, "open", "open")
}

// The other network does not get as far as the login page until the next look at the address: the first connection counts
func TestTailPortForeignConnection(t *testing.T) {
	b := newBothTest(t)
	b.tail.recheck = time.Hour
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.start(t)
	b.wait(t, "open", "open")
	if x := b.get(tailTest); x != tailTest {
		t.Fatalf("Tailscale: %q", x)
	}
	b.ip.Store(nil)
	b.foreign.Store(ptr("eth0"))
	if x := b.get(tailTest); x != "closed" {
		t.Errorf("answered to another network: %q", x)
	}
	b.wait(t, "no_tailscale_address", "open")
	if b.audited(t, "not_tailscale") != 1 {
		t.Error("not in the audit log")
	}
}

// Many connections over one network do not push out those of the other one
func TestBothNetworksLimits(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.start(t)
	b.wait(t, "open", "open")
	c := b.connect(t, tailTest)
	time.Sleep(50 * time.Millisecond) // it is the oldest one
	first := b.connect(t, lanTest)
	for range maxConns {
		b.connect(t, lanTest)
	}
	if !closed(first, 2*time.Second) {
		t.Error("no limit on the network")
	}
	if closed(c, 50*time.Millisecond) {
		t.Error("the connection over Tailscale was closed")
	}
}

// A session is on the network that its WebSocket came in on, and video goes to the engines of both networks
func TestBothNetworksWebSocket(t *testing.T) {
	b := newBothTest(t)
	b.ip.Store(ptr(net.ParseIP(tailTest).To4()))
	b.startWith(t, b.Handler())
	b.wait(t, "open", "open")
	if es := b.engines(); len(es) != 2 || es[0] != b.engine.Load() || es[1] != b.lanEngine.Load() || es[0] == es[1] {
		t.Fatalf("engines %v", es)
	}
	ck := login(t, b.Server)
	for _, addr := range []string{tailTest, lanTest} {
		h := http.Header{"Origin": {"https://" + ts + ":8443"}, "Cookie": {ck.String()}}
		ws, _, err := websocket.Dial(t.Context(), "ws://"+net.JoinHostPort(addr, b.port)+"/ws",
			&websocket.DialOptions{HTTPHeader: h, Host: ts + ":8443", Subprotocols: wsProtocols(ck)})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		var local netip.Addr
		for i := 0; i < 400 && local.String() != addr; i++ {
			time.Sleep(5 * time.Millisecond)
			b.mu.Lock()
			if b.cur != nil {
				local = b.cur.local
			}
			b.mu.Unlock()
		}
		if local.String() != addr {
			t.Errorf("a session over %s is on %v", addr, local)
		}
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
		b.closeNetwork(l, lan, "interface_missing", true)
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
