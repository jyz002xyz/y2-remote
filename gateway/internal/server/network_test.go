package server

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

func TestMakePlanNetwork(t *testing.T) {
	good := func() Config {
		return Config{Listen: "network:8443", ICEPort: 8444, RPID: ts, AllowHosts: []string{ts}, TLSCert: "c.pem", TLSKey: "k.pem",
			AllowNetwork: []string{"10.8.0.0/24 if:wg0"}}
	}
	p, err := MakePlan(good())
	if err != nil {
		t.Fatal(err)
	}
	if p.Network == nil || p.Loopback || p.ListenIP != nil || p.ICEIP != nil || p.ListenPort != 8443 || !p.PerSourceLimit() {
		t.Fatalf("%+v", p)
	}
	for h := range p.Hosts {
		if !strings.HasPrefix(h, ts) {
			t.Errorf("Host %q accepted", h)
		}
	}
	c := good()
	c.ICEIP = "network"
	if _, err := MakePlan(c); err != nil {
		t.Error(err)
	}
	for name, mod := range map[string]func(*Config){
		"no allow-network":          func(c *Config) { c.AllowNetwork = nil },
		"two networks":              func(c *Config) { c.AllowNetwork = append(c.AllowNetwork, "10.9.0.0/24 if:wg1") },
		"bad network":               func(c *Config) { c.AllowNetwork = []string{"0.0.0.0/0 if:wg0"} },
		"no TLS":                    func(c *Config) { c.TLSCert, c.TLSKey = "", "" },
		"localhost":                 func(c *Config) { c.RPID = "localhost" },
		"ICE elsewhere":             func(c *Config) { c.ICEIP = "100.64.0.1" },
		"only ICE on the network":   func(c *Config) { c.Listen, c.ICEIP = "127.0.0.1:8443", "network" },
		"bad port":                  func(c *Config) { c.Listen = "network:0" },
		"an address in the network": func(c *Config) { c.Listen = "10.8.0.1:8443" },
		"same port":                 func(c *Config) { c.ICEPort = 8443 },
	} {
		c := good()
		mod(&c)
		if _, err := MakePlan(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// allow-network alone opens nothing
	c = base()
	c.AllowNetwork = []string{"10.8.0.0/24 if:wg0"}
	other, err := MakePlan(c)
	if err != nil || other.Network != nil {
		t.Errorf("%+v %v", other, err)
	}
	for _, x := range []struct {
		plan *Plan
		os   string
		ok   bool
	}{{p, "linux", true}, {p, "windows", false}, {p, "darwin", false}, {other, "windows", true}} {
		if err := x.plan.CheckOS(x.os); (err == nil) != x.ok {
			t.Errorf("network %v on %s: %v", x.plan.Network, x.os, err)
		}
	}
}

// gateLog is a networkGate whose openings and closings are recorded.
type gateLog struct {
	*networkGate
	mu      sync.Mutex
	events  []string
	openErr error
	clock   time.Time
	asleep  time.Duration
}

func newGateLog() *gateLog {
	l := &gateLog{clock: time.Now()}
	l.networkGate = &networkGate{log: slog.New(slog.DiscardHandler), interval: time.Millisecond, maxAge: 10 * time.Second,
		slept: func() time.Duration { l.mu.Lock(); defer l.mu.Unlock(); return l.asleep },
		now:   func() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.clock }}
	l.open = func(st vpnnet.State) (func(string), error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.openErr != nil {
			return nil, l.openErr
		}
		l.events = append(l.events, "open "+st.Addr.String())
		return func(reason string) {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.events = append(l.events, "close "+reason)
		}, nil
	}
	return l
}

func (l *gateLog) take() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := strings.Join(l.events, ", ")
	l.events = nil
	return s
}

func (l *gateLog) advance(d time.Duration) {
	l.mu.Lock()
	l.clock = l.clock.Add(d)
	l.mu.Unlock()
}

func TestNetworkGate(t *testing.T) {
	g := newGateLog()
	a := vpnnet.State{Index: 5, Addr: netip.MustParseAddr("10.8.0.1")}
	b := vpnnet.State{Index: 6, Addr: netip.MustParseAddr("10.8.0.1")} // the interface was made again
	step := func(st vpnnet.State, err error, want, status string) {
		t.Helper()
		g.update(g.now(), st, err)
		if got := g.take(); got != want {
			t.Fatalf("%q, want %q", got, want)
		}
		if got := g.status(); got != status {
			t.Fatalf("status %q, want %q", got, status)
		}
	}
	if s := g.status(); s != "not_checked" {
		t.Fatal(s)
	}
	step(vpnnet.State{}, vpnnet.ReasonMissing, "", "interface_missing")
	step(a, nil, "open 10.8.0.1", "open")
	step(a, nil, "", "open")
	step(b, nil, "close address_changed, open 10.8.0.1", "open")
	// One failed check is enough
	step(vpnnet.State{}, vpnnet.ReasonUnknown, "close check_failed", "check_failed")
	step(vpnnet.State{}, vpnnet.ReasonUnknown, "", "check_failed")
	g.openErr = errors.New("in use")
	step(b, nil, "", "cannot_listen")
	g.openErr = nil
	step(b, nil, "open 10.8.0.1", "open")
	// The listener broke: closed, and opened again by the next check. A late report about an older one is ignored
	g.failed(a)
	if e := g.take(); e != "" {
		t.Fatal(e)
	}
	g.failed(b)
	if e := g.take(); e != "close listener_failed" {
		t.Fatal(e)
	}
	step(b, nil, "open 10.8.0.1", "open")
	// A check that took too long tells nothing about now
	started := g.now()
	g.advance(11 * time.Second)
	g.update(started, b, nil)
	if e := g.take(); e != "close check_overdue" {
		t.Fatal(e)
	}
	step(b, nil, "open 10.8.0.1", "open")
	// Nothing changes while shutting down
	g.stop()
	step(vpnnet.State{}, vpnnet.ReasonMissing, "", "open")
}

// A check that hangs closes the network, without the checking goroutine
func TestNetworkGateWatchdog(t *testing.T) {
	g := newGateLog()
	g.now, g.maxAge = time.Now, 200*time.Millisecond
	hang := make(chan struct{})
	defer close(hang)
	n := 0
	g.check = func() (vpnnet.State, error) {
		if n++; n > 3 {
			<-hang
		}
		return vpnnet.State{Index: 5, Addr: netip.MustParseAddr("10.8.0.1")}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go g.run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for g.status() != "check_overdue" {
		if time.Now().After(deadline) {
			t.Fatalf("still %s", g.status())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e := g.take(); e != "open 10.8.0.1, close check_overdue" {
		t.Fatal(e)
	}
}

// Opening hangs after the sockets are open (writing a log, for example): they are closed all the same, and opened again
// once it goes on
func TestNetworkGateWatchdogOpening(t *testing.T) {
	g := newGateLog()
	g.now, g.maxAge = time.Now, 200*time.Millisecond
	hang, closed := make(chan struct{}), make(chan struct{})
	open := g.open
	first := true
	g.open = func(st vpnnet.State) (func(string), error) {
		fn, err := open(st)
		if first {
			first = false
			kill := func() { close(closed) }
			g.sockets.Store(&kill)
			<-hang
		}
		return fn, err
	}
	g.check = func() (vpnnet.State, error) {
		return vpnnet.State{Index: 5, Addr: netip.MustParseAddr("10.8.0.1")}, nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go g.run(ctx)
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the sockets stayed open")
	}
	close(hang)
	g.waitFor(t, "open 10.8.0.1, close check_overdue, open 10.8.0.1")
}

// Closing the network ends the connection in use, with the reason
func TestCloseNetworkEndsSession(t *testing.T) {
	s := newTestServer(t, Config{Listen: "network:8443", ICEPort: 8444, RPID: ts, AllowHosts: []string{ts}, TLSCert: "c", TLSKey: "k",
		AllowNetwork: []string{"10.8.0.0/24 if:wg0"}})
	s.log = slog.New(slog.DiscardHandler)
	ss := newTestSession()
	ss.ctx, ss.cancel = context.WithCancel(t.Context())
	s.cur = ss
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e, err := rtc.NewEngine(net.IPv4(127, 0, 0, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	s.engine.Store(e)
	s.closeNetwork(l, e, "interface_missing", true)
	if ss.endReason != "network_closed" || ss.ctx.Err() == nil || s.engine.Load() != nil {
		t.Fatalf("reason %q, context %v, engine %v", ss.endReason, ss.ctx.Err(), s.engine.Load())
	}
}

// A device on the LAN can make the network open and close all the time. That must not fill the audit log
func TestNetworkLines(t *testing.T) {
	now := time.Unix(0, 0)
	n := newNetworkLines()
	n.bucket.WithClock(func() time.Time { return now })
	recorded := 0
	for range 500 {
		if ok, fields := n.next(); ok {
			recorded++
			if fields != nil {
				t.Fatalf("fields %v before anything was omitted", fields)
			}
		}
	}
	if recorded != networkLogBurst {
		t.Fatalf("%d recorded, want %d", recorded, networkLogBurst)
	}
	now = now.Add(61 * time.Second)
	if ok, fields := n.next(); !ok || fields["omitted"] != 500-networkLogBurst {
		t.Fatalf("%v %v", ok, fields)
	}
	if ok, _ := n.next(); ok {
		t.Fatal("two records within a minute")
	}
}

// An opening that was not recorded is not followed by a record of the closing
func TestCloseNetworkUnrecorded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	s := newTestServer(t, Config{Listen: "network:8443", ICEPort: 8444, RPID: ts, AllowHosts: []string{ts}, TLSCert: "c", TLSKey: "k",
		AllowNetwork: []string{"10.8.0.0/24 if:wg0"}})
	s.log = slog.New(slog.DiscardHandler)
	a, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.audit = a
	for _, record := range []bool{false, true} {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		e, err := rtc.NewEngine(net.IPv4(127, 0, 0, 1), 0)
		if err != nil {
			t.Fatal(err)
		}
		s.closeNetwork(l, e, "router_differs", record)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), "network_closed"); got != record {
			t.Fatalf("recorded %v, want %v: %s", got, record, b)
		}
	}
}

func (l *gateLog) waitFor(t *testing.T, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		l.mu.Lock()
		got = strings.Join(l.events, ", ")
		l.mu.Unlock()
		if got == want {
			l.take()
			return
		}
	}
	t.Fatalf("%q, want %q", got, want)
}

// After waking up nothing gets in, and the network is closed and checked again before it opens
func TestNetworkGateSleep(t *testing.T) {
	g := newGateLog()
	g.now, g.interval = time.Now, time.Hour // so that only a reported change causes a check
	g.maxAge = time.Second
	st := vpnnet.State{Index: 5, Addr: netip.MustParseAddr("192.168.1.2")}
	var change func(bool)
	ready := make(chan struct{})
	g.watchChanges = func(ctx context.Context, f func(bool)) {
		change = f
		close(ready)
		<-ctx.Done()
	}
	var mu sync.Mutex
	var checkErr error
	during := func() {}
	g.check = func() (vpnnet.State, error) {
		mu.Lock()
		defer mu.Unlock()
		during()
		return st, checkErr
	}
	set := func(err error, f func()) { mu.Lock(); checkErr, during = err, f; mu.Unlock() }
	sleep := func() { g.mu.Lock(); g.asleep += time.Minute; g.mu.Unlock() }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go g.run(ctx)
	<-ready
	if s := g.status(); s != "not_checked" && s != "not_watched" {
		t.Fatalf("open before changes are watched: %s", s)
	}
	change(true)
	g.waitFor(t, "open 192.168.1.2")
	if !g.awake() {
		t.Fatal("not awake")
	}
	set(vpnnet.ReasonNoAddress, func() {})
	sleep()
	if g.awake() {
		t.Fatal("connections are still accepted after waking up")
	}
	g.waitFor(t, "close slept")
	change(true)
	time.Sleep(200 * time.Millisecond)
	// It sleeps again in the middle of a check: what the check found does not count
	set(nil, sleep)
	change(true)
	for i := 0; g.status() != "slept"; i++ {
		if i > 1000 {
			t.Fatal(g.status())
		}
		time.Sleep(time.Millisecond)
	}
	if e := g.take(); e != "" {
		t.Fatal(e)
	}
	set(nil, func() {})
	change(true)
	g.waitFor(t, "open 192.168.1.2")
	// Losing sight of changes closes it at once
	change(false)
	g.waitFor(t, "close not_watched")
}

// Sleep counts, also where the monotonic clock stops during it; setting the clock back does not hide the time
func TestAge(t *testing.T) {
	now := time.Now()
	wall := now.Round(0)
	if a := age(wall.Add(time.Hour), now); a != time.Hour {
		t.Error(a)
	}
	if a := age(now.Add(20*time.Second), now); a != 20*time.Second {
		t.Error(a)
	}
	if a := age(wall.Add(-time.Hour), wall); a > 0 {
		t.Error(a)
	}
}
