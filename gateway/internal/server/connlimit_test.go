package server

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"testing"
)

// fakeConn is a connection from a chosen address that records whether it was closed.
type fakeConn struct {
	net.Conn
	from   net.Addr
	closed bool
}

func (f *fakeConn) RemoteAddr() net.Addr { return f.from }
func (f *fakeConn) Close() error         { f.closed = true; return nil }

type limitTest struct {
	t *testing.T
	c *connLimit
	n int
}

func newLimitTest(t *testing.T) *limitTest {
	return &limitTest{t: t, c: newConnLimit(maxConns, maxConnsPerSource, slog.New(slog.DiscardHandler))}
}

func (l *limitTest) open(ip string) (*fakeConn, *limitedConn) {
	l.t.Helper()
	l.n++
	f := &fakeConn{from: &net.TCPAddr{IP: net.ParseIP(ip), Port: 1024 + l.n%60000}}
	return f, l.c.add(f)
}

// The connections of the owner: one shown as a WebSocket and one idle
func (l *limitTest) owner(ip string) (check func()) {
	ws, lc := l.open(ip)
	l.c.connState(lc, http.StateHijacked)
	idle, _ := l.open(ip)
	return func() {
		l.t.Helper()
		if ws.closed || idle.closed {
			l.t.Fatalf("the owner's connections were closed (WebSocket %v, other %v)", ws.closed, idle.closed)
		}
		if f, lc := l.open(ip); lc == nil || f.closed {
			l.t.Fatal("the owner cannot open another connection")
		}
	}
}

// One source that opens many connections replaces only its own
func TestConnLimitOneSource(t *testing.T) {
	l := newLimitTest(t)
	check := l.owner("100.64.0.1")
	for range 10 * maxConns {
		if _, lc := l.open("100.64.0.9"); lc == nil {
			t.Fatal("a new connection should replace an old one of the same source")
		}
	}
	if n := l.c.count(); n != maxConnsPerSource+2 {
		t.Fatalf("open connections: %d", n)
	}
	check()
}

// Several sources that fill all slots replace each other's connections, not those of a source that holds a few
func TestConnLimitManySources(t *testing.T) {
	l := newLimitTest(t)
	check := l.owner("100.64.0.1")
	for i := range 20 * maxConns {
		l.open(fmt.Sprintf("100.64.1.%d", i%20))
		l.open(fmt.Sprintf("2001:db8::%x", i+1)) // one device with many addresses
	}
	if n := l.c.count(); n != maxConns {
		t.Fatalf("open connections: %d", n)
	}
	check()
}

// Many sources that hold a few connections each do not get those of the owner's browser closed while it loads the page
func TestConnLimitFewPerSource(t *testing.T) {
	for _, each := range []int{1, 4, fewConns, fewConns + 1} {
		l := newLimitTest(t)
		ws, lc := l.open("100.64.0.1")
		l.c.connState(lc, http.StateHijacked)
		for i := range maxConns {
			l.open(fmt.Sprintf("100.64.%d.%d", 1+i/each/250, i/each%250))
		}
		var page []*fakeConn
		for range 6 {
			f, _ := l.open("100.64.0.1")
			page = append(page, f)
		}
		for i, f := range append(page, ws) {
			if f.closed {
				t.Errorf("%d per source: connection %d of the owner was closed", each, i)
			}
		}
		if n := l.c.count(); n != maxConns {
			t.Errorf("%d per source: open connections: %d", each, n)
		}
	}
}

// Each device of an IPv6 VPN is a source of its own
func TestConnLimitVPN(t *testing.T) {
	l := newLimitTest(t)
	l.c.vpn = netip.MustParsePrefix("fd00:1234::/64")
	check := l.owner("fd00:1234::10")
	for range 2 * maxConns {
		l.open("fd00:1234::66")
	}
	check()
}

// Everything relayed by tailscale serve comes from loopback: it may use all slots, and new connections still get in
func TestConnLimitLoopback(t *testing.T) {
	l := newLimitTest(t)
	ws, lc := l.open("127.0.0.1")
	l.c.connState(lc, http.StateHijacked)
	for range 3 * maxConns {
		if _, lc := l.open("127.0.0.1"); lc == nil {
			t.Fatal("a new connection should replace the oldest one")
		}
	}
	if n := l.c.count(); n != maxConns || ws.closed {
		t.Fatalf("open connections: %d, WebSocket closed: %v", n, ws.closed)
	}
}

// A source whose connections are all WebSockets does not take the slots of others
func TestConnLimitSourceOfWebSockets(t *testing.T) {
	l := newLimitTest(t)
	other, _ := l.open("100.64.0.1")
	for range maxConnsPerSource {
		_, lc := l.open("100.64.0.9")
		l.c.connState(lc, http.StateHijacked)
	}
	if f, lc := l.open("100.64.0.9"); lc != nil || !f.closed {
		t.Fatal("the new connection should be closed")
	}
	if other.closed {
		t.Fatal("the connection of another source was closed")
	}
}
