package netutil

import (
	"errors"
	"net"
	"net/netip"
	"testing"
	"time"
)

// The filter of a bound socket: only peers in the range, and none with an address of this machine
func TestOwnAddrs(t *testing.T) {
	calls := 0
	list := []net.Addr{&net.IPNet{IP: net.ParseIP("10.8.0.1"), Mask: net.CIDRMask(24, 32)}, &net.IPNet{IP: net.ParseIP("fd00::1"), Mask: net.CIDRMask(64, 128)}}
	var fail error
	o := &ownAddrs{list: func() ([]net.Addr, error) { calls++; return list, fail }}
	a := netip.MustParseAddr
	for range 3 {
		if !o.has(a("10.8.0.1")) || !o.has(a("fd00::1")) || o.has(a("10.8.0.2")) {
			t.Fatal("wrong addresses")
		}
	}
	if calls != 1 {
		t.Fatalf("%d calls", calls)
	}
	o.at = time.Now().Add(-2 * ownAddrsAge)
	list = append(list, &net.IPNet{IP: net.ParseIP("10.8.0.2"), Mask: net.CIDRMask(24, 32)})
	if !o.has(a("10.8.0.2")) {
		t.Fatal("a new address is not known")
	}
	o.at = time.Now().Add(-2 * ownAddrsAge)
	fail = errors.New("x")
	if !o.has(a("10.8.0.3")) {
		t.Fatal("unknown addresses must be refused")
	}
}

func TestBoundNeedsInterface(t *testing.T) {
	b := Binding{Peers: netip.MustParsePrefix("127.0.0.0/8")}
	if l, err := ListenBound("tcp4", "127.0.0.1:0", b); err == nil {
		_ = l.Close()
		t.Error("TCP: bound to no interface")
	}
	if c, err := ListenPacketBound("udp4", "127.0.0.1:0", b); err == nil {
		_ = c.Close()
		t.Error("UDP: bound to no interface")
	}
}

// A UDP socket drops packets from outside the range, and sends none there
func TestFilterPacketConn(t *testing.T) {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	inside, err := net.ListenPacket("udp4", "127.0.0.2:0")
	if err != nil {
		t.Skip("no second loopback address:", err)
	}
	defer inside.Close()
	outside, err := net.ListenPacket("udp4", "127.0.0.3:0")
	if err != nil {
		t.Skip("no third loopback address:", err)
	}
	defer outside.Close()
	u := c.(*net.UDPConn)
	b := Binding{Peers: netip.MustParsePrefix("127.0.0.2/32")}
	f := &filterPacketConn{PacketConn: u, u: u, f: b.filter()}
	for _, p := range []net.PacketConn{outside, inside} {
		if _, err := p.WriteTo([]byte(p.LocalAddr().String()), c.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 100)
	n, from, err := f.ReadFrom(buf)
	if err != nil || string(buf[:n]) != inside.LocalAddr().String() || from.String() != inside.LocalAddr().String() {
		t.Fatalf("%q from %v: %v", buf[:n], from, err)
	}
	if _, err := f.WriteTo([]byte("x"), outside.LocalAddr()); err != nil {
		t.Fatal(err)
	}
	_ = outside.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := outside.ReadFrom(buf); err == nil {
		t.Error("sent to an address outside the range")
	}
}
