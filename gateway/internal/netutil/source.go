package netutil

import "net/netip"

// LoopbackSource is the Source of every loopback connection.
const LoopbackSource = "loopback"

// Source returns the unit by which limits count the peer at remoteAddr ("host:port").
//
//   - Loopback is one source: connections relayed by tailscale serve all come from there, and the headers it adds are
//     not trusted, because any program on this machine can send them.
//   - An IPv6 peer is its /64, since one device can take any number of addresses in it. The Tailscale range is the
//     exception: all devices of a tailnet are in the same /64, and a device cannot choose its address there.
//     The same goes for vpn, the range of a VPN the gateway listens on (the zero Prefix if there is none).
//   - Otherwise it is the address.
//
// It returns "" if remoteAddr cannot be parsed.
func Source(remoteAddr string, vpn netip.Prefix) string {
	ap, err := netip.ParseAddrPort(remoteAddr)
	if err != nil {
		return ""
	}
	a := ap.Addr().Unmap().WithZone("")
	switch {
	case a.IsLoopback():
		return LoopbackSource
	case a.Is4() || isTailnetAddr(a) || vpn.Contains(a):
		return a.String()
	}
	p, err := a.Prefix(64)
	if err != nil {
		return ""
	}
	return p.String()
}
