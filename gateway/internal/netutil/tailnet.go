package netutil

import (
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"time"
)

var (
	tailnetV4 = netip.MustParsePrefix("100.64.0.0/10")
	tailnetV6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	// Tailscale gives no device an address in this part of its range, which ChromeOS uses for its virtual machines
	notTailnet = netip.MustParsePrefix("100.115.92.0/23")
)

// IsTailnet reports whether ip is in the Tailscale address range (100.64.0.0/10 without the part of ChromeOS,
// fd7a:115c:a1e0::/48).
func IsTailnet(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && isTailnetAddr(a)
}

// IsTailnetV6 reports whether ip is in Tailscale's own IPv6 range.
func IsTailnetV6(ip net.IP) bool {
	a, ok := netip.AddrFromSlice(ip)
	return ok && tailnetV6.Contains(a)
}

// OverlapsTailnet reports whether p has addresses in the Tailscale address range.
func OverlapsTailnet(p netip.Prefix) bool { return tailnetV4.Overlaps(p) || tailnetV6.Overlaps(p) }

func isTailnetAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return tailnetV4.Contains(a) && !notTailnet.Contains(a) || tailnetV6.Contains(a)
}

// peerFilter decides which peers a socket on a Tailscale address accepts. Binding to the address is not enough to be
// reachable through Tailscale only: an operating system may also accept packets for it that arrive on another
// interface (Linux does), so a device on the same LAN could reach it with a route to this machine. Only the peer's
// address is looked at, not the interface: TLS and the passkey do not rely on this filter. (The sockets for an allowed
// network use it too, and are bound to the interface as well; see Binding.)
type peerFilter struct {
	allow func(netip.Addr) bool
	valid func() bool // nil, or whether anything is accepted now (Binding.Valid)
	msg   string      // the warning

	mu   sync.Mutex
	last time.Time // last warning (at most one per minute)
}

const tailnetMsg = "ignoring traffic to the Tailscale address from an address outside Tailscale"

func (f *peerFilter) ok(from netip.Addr) bool {
	if f.valid != nil && !f.valid() {
		return false
	}
	if f.allow(from.Unmap().WithZone("")) {
		return true
	}
	f.mu.Lock()
	warn := time.Since(f.last) >= time.Minute
	if warn {
		f.last = time.Now()
	}
	f.mu.Unlock()
	if warn {
		slog.Warn(f.msg, "remote", from.String())
	}
	return false
}

// filterTCP returns l, or on a Tailscale address l with the filter.
func filterTCP(l net.Listener) net.Listener {
	if a, ok := l.Addr().(*net.TCPAddr); ok && IsTailnet(a.IP) {
		return &filterListener{Listener: l, f: &peerFilter{allow: isTailnetAddr, msg: tailnetMsg}}
	}
	return l
}

// filterUDP returns c, or on a Tailscale address (local) c with the filter.
func filterUDP(c net.PacketConn, local net.Addr) net.PacketConn {
	u, isUDP := c.(*net.UDPConn)
	if a, ok := local.(*net.UDPAddr); ok && isUDP && IsTailnet(a.IP) {
		return &filterPacketConn{PacketConn: u, u: u, f: &peerFilter{allow: isTailnetAddr, msg: tailnetMsg}}
	}
	return c
}

// filterListener closes connections from peers that the filter refuses.
type filterListener struct {
	net.Listener
	f *peerFilter
}

func (l *filterListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok && l.f.ok(a.AddrPort().Addr()) {
			return c, nil
		}
		_ = c.Close()
	}
}

// filterPacketConn drops packets from peers that the filter refuses. ReadFromAddrPort and WriteToAddrPort are the
// interface that pion/ice uses to avoid an allocation per packet. The other methods of *net.UDPConn, which would read
// and write past the filter, are not available.
type filterPacketConn struct {
	net.PacketConn // u
	u              *net.UDPConn
	f              *peerFilter
}

func (c *filterPacketConn) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	for {
		n, a, err := c.u.ReadFromUDPAddrPort(b)
		if err != nil || c.f.ok(a.Addr()) {
			return n, a, err
		}
	}
}

func (c *filterPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, a, err := c.ReadFromAddrPort(b)
	if err != nil {
		return n, nil, err
	}
	return n, net.UDPAddrFromAddrPort(a), nil
}

// WriteToAddrPort sends nothing to refused peers: the addresses that ICE tries come from the client, and an answer
// would be dropped anyway.
func (c *filterPacketConn) WriteToAddrPort(b []byte, a netip.AddrPort) (int, error) {
	if !c.f.allow(a.Addr().Unmap().WithZone("")) {
		return len(b), nil
	}
	return c.u.WriteToUDPAddrPort(b, a)
}

func (c *filterPacketConn) WriteTo(b []byte, a net.Addr) (int, error) {
	u, ok := a.(*net.UDPAddr)
	if !ok {
		return 0, net.InvalidAddrError("not a UDP address")
	}
	return c.WriteToAddrPort(b, u.AddrPort())
}
