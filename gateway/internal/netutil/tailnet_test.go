package netutil

import (
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pion/ice/v4"
)

func TestIsTailnet(t *testing.T) {
	for s, want := range map[string]bool{
		"100.64.0.1": true, "100.127.255.254": true, "100.63.255.255": false, "100.128.0.0": false,
		"::ffff:100.64.0.1": true, "fd7a:115c:a1e0::1": true, "fd7a:115c:a1e1::1": false,
		"127.0.0.1": false, "192.168.1.2": false, "::1": false,
		"100.115.91.255": true, "100.115.92.0": false, "::ffff:100.115.93.255": false, "100.115.94.0": true,
	} {
		if got := IsTailnet(net.ParseIP(s)); got != want {
			t.Errorf("%s: %v", s, got)
		}
	}
	if IsTailnet(nil) {
		t.Error("nil")
	}
}

// Sockets on other addresses are not filtered
func TestListenLoopbackNotFiltered(t *testing.T) {
	l, err := Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, ok := l.(*filterListener); ok {
		t.Error("the loopback listener is filtered")
	}
	c, err := ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, ok := c.(*filterPacketConn); ok {
		t.Error("the loopback UDP socket is filtered")
	}
}

// listenerAt is a listener that says it is bound to another address.
type listenerAt struct {
	net.Listener
	addr net.Addr
}

func (l listenerAt) Addr() net.Addr { return l.addr }

// Sockets on Tailscale's addresses are filtered, and only those
func TestFilteredAddresses(t *testing.T) {
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	inside, outside := netip.MustParseAddr("100.100.1.2"), netip.MustParseAddr("192.168.1.2")
	for s, want := range map[string]bool{
		"100.64.0.1": true, "::ffff:100.64.0.1": true, "fd7a:115c:a1e0::1": true,
		"127.0.0.1": false, "192.168.1.2": false, "::1": false, "0.0.0.0": false,
	} {
		ip := net.ParseIP(s)
		l, tcp := filterTCP(listenerAt{addr: &net.TCPAddr{IP: ip}}).(*filterListener)
		c, udp := filterUDP(u, &net.UDPAddr{IP: ip}).(*filterPacketConn)
		if tcp != want || udp != want {
			t.Errorf("%s: filtered TCP %v UDP %v, want %v", s, tcp, udp, want)
		}
		if tcp && (!l.f.ok(inside) || l.f.ok(outside)) || udp && (!c.f.ok(inside) || c.f.ok(outside)) {
			t.Errorf("%s: wrong peers", s)
		}
	}
	// No way around the filter for a library that looks for more methods
	var c any = filterUDP(u, &net.UDPAddr{IP: net.ParseIP("100.64.0.1")})
	if _, ok := c.(interface {
		ReadFromUDPAddrPort([]byte) (int, netip.AddrPort, error)
	}); ok {
		t.Error("packets can be read past the filter")
	}
	if _, ok := c.(syscall.Conn); ok {
		t.Error("the socket can be used past the filter")
	}
}

// Every listening socket of the gateway goes through this package. (The settings only try whether an address is free.)
func TestOnlyNetutilListens(t *testing.T) {
	direct := regexp.MustCompile(`\bnet\.Listen(TCP|UDP|Packet)?\(|\bListenConfig\b|\.ListenAndServe`)
	n := 0
	err := filepath.WalkDir("../..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		p = filepath.ToSlash(p)
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n++
		switch {
		case strings.Contains(p, "/internal/netutil/"), strings.Contains(p, "/cmd/selftest-"),
			strings.HasSuffix(p, "/internal/settings/manager.go"):
			return nil
		}
		for i, line := range strings.Split(string(b), "\n") {
			if code, _, _ := strings.Cut(line, "//"); direct.MatchString(code) && !strings.Contains(code, "netutil.") {
				t.Errorf("%s:%d: opens a listening socket without netutil", p, i+1)
			}
		}
		return nil
	})
	if err != nil || n < 50 {
		t.Fatalf("read %d files: %v", n, err)
	}
}

// only returns a filter for one of two loopback addresses, which stand for a peer inside and one outside Tailscale.
func only(ip string) *peerFilter {
	want := netip.MustParseAddr(ip)
	return &peerFilter{allow: func(a netip.Addr) bool { return a == want }}
}

// needAliases skips the test where only 127.0.0.1 of the loopback network is configured (macOS).
func needAliases(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.2:0")
	if err != nil {
		t.Skip("127.0.0.2 is not available")
	}
	l.Close()
}

func TestListenerRefusesOtherPeers(t *testing.T) {
	needAliases(t)
	inner, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &filterListener{Listener: inner, f: only("127.0.0.3")}
	defer l.Close()
	accepted := make(chan net.Conn, 2)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- c
		}
	}()
	dial := func(from string) net.Conn {
		d := net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}, Timeout: 3 * time.Second}
		c, err := d.Dial("tcp4", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	out := dial("127.0.0.2")
	_ = out.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := out.Read(make([]byte, 1)); err == nil {
		t.Error("the refused connection got data")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("the refused connection was not closed")
	}
	dial("127.0.0.3")
	select {
	case c := <-accepted:
		defer c.Close()
		if h, _, _ := net.SplitHostPort(c.RemoteAddr().String()); h != "127.0.0.3" {
			t.Errorf("accepted %s", h)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the allowed peer was not accepted")
	}
}

func TestPacketConnDropsOtherPeers(t *testing.T) {
	needAliases(t)
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	var c net.PacketConn = &filterPacketConn{PacketConn: u, u: u, f: only("127.0.0.3")}
	if _, ok := c.(ice.AddrPortReaderWriter); !ok {
		t.Error("pion/ice would allocate for each packet")
	}
	send := func(from, text string) {
		s, err := net.DialUDP("udp4", &net.UDPAddr{IP: net.ParseIP(from)}, u.LocalAddr().(*net.UDPAddr))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if _, err := s.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	send("127.0.0.2", "outside")
	send("127.0.0.3", "inside")
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b := make([]byte, 16)
	n, a, err := c.ReadFrom(b)
	if err != nil || string(b[:n]) != "inside" {
		t.Fatalf("%q from %v: %v", b[:n], a, err)
	}
	if _, ok := a.(*net.UDPAddr); !ok {
		t.Errorf("address type %T", a)
	}

	// Nothing is sent to other peers
	recv := func(ip string) *net.UDPConn {
		r, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	outside, inside := recv("127.0.0.2"), recv("127.0.0.3")
	for _, r := range []*net.UDPConn{outside, inside} {
		if n, err := c.WriteTo([]byte("x"), r.LocalAddr()); n != 1 || err != nil {
			t.Errorf("WriteTo %s: %d %v", r.LocalAddr(), n, err)
		}
	}
	_ = inside.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, _, err := inside.ReadFrom(b); err != nil {
		t.Errorf("the allowed peer got nothing: %v", err)
	}
	_ = outside.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, _, err := outside.ReadFrom(b); err == nil {
		t.Error("the refused peer got a packet")
	}
}
