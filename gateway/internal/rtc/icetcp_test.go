package rtc

import (
	"net"
	"net/netip"
	"testing"
)

type fakeConn struct {
	net.Conn
	remote netip.AddrPort
	closed bool
}

func (c *fakeConn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(c.remote) }
func (c *fakeConn) Close() error         { c.closed = true; return nil }

func TestTCPLimit(t *testing.T) {
	l := newTCPLimit(nil, 4, 2)
	add := func(addr string) *fakeConn {
		c := &fakeConn{remote: netip.MustParseAddrPort(addr)}
		if l.add(c) == nil {
			c.closed = true
		}
		return c
	}
	a1 := add("100.64.0.1:1")
	a2 := add("100.64.0.1:2")
	b1 := add("100.64.0.2:1")
	a3 := add("100.64.0.1:3") // the address is at its limit: its own oldest connection goes
	if !a1.closed || a2.closed || a3.closed || b1.closed {
		t.Fatalf("limit per address: %v %v %v %v", a1.closed, a2.closed, a3.closed, b1.closed)
	}
	l.use(a2.remote)
	c1 := add("100.64.0.3:1") // 4 connections
	d1 := add("100.64.0.4:1") // over the total: the oldest one without a session goes
	if a2.closed || !b1.closed || a3.closed || c1.closed || d1.closed {
		t.Fatalf("total limit: %v %v %v %v %v", a2.closed, b1.closed, a3.closed, c1.closed, d1.closed)
	}
	l.use(a3.remote)
	if a4 := add("100.64.0.1:4"); !a4.closed || a2.closed || a3.closed {
		t.Fatal("a connection that carries a session was replaced")
	}
	if len(l.conns) != 4 {
		t.Fatalf("%d connections, want 4", len(l.conns))
	}
	for c := range l.conns {
		_ = c.Close()
	}
	if len(l.conns) != 0 {
		t.Fatal("closed connections are still counted")
	}
}
