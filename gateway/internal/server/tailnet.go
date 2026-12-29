package server

import (
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
)

// Interface is a network interface as CheckTailnetAddr sees it.
type Interface struct {
	Name   string
	Addrs  []net.IP
	Tunnel bool // it may be a tunnel: no Ethernet or Wi-Fi, whose addresses others in that network can choose
}

// named reports whether i has the name that Tailscale gives its interface on Linux and Windows.
func (i Interface) named() bool { return strings.HasPrefix(strings.ToLower(i.Name), "tailscale") }

// tailscale reports whether i is Tailscale's interface by its name, or by an address in Tailscale's own IPv6 range. The
// address counts on a tunnel only: on a LAN, any device can announce an IPv6 range.
func (i Interface) tailscale() bool {
	return i.named() || i.Tunnel && slices.ContainsFunc(i.Addrs, netutil.IsTailnetV6)
}

// SystemInterfaces lists the network interfaces of this machine with their addresses.
func SystemInterfaces() ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []Interface
	for _, i := range ifs {
		addrs, err := i.Addrs()
		if err != nil {
			continue // the interface went away meanwhile
		}
		// Windows does not mark tunnels in a way that can be relied on
		e := Interface{Name: i.Name, Tunnel: i.Flags&net.FlagPointToPoint != 0 || runtime.GOOS == "windows"}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				e.Addrs = append(e.Addrs, n.IP)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// CheckTailnetAddr checks that an address in the Tailscale address range belongs to Tailscale on this machine: other
// networks (some internet providers, other VPNs) use 100.64.0.0/10 too. It is accepted if the interface holding it is
// named tailscale*, or is a tunnel that also holds an address in Tailscale's own IPv6 range, or if tailscaleIPs (the
// output of `tailscale ip`, asked only when the interface is a tunnel that does not tell) contains it. Loopback addresses
// and addresses that no interface holds are accepted: listening on the latter fails, and is retried, until Tailscale is up.
func CheckTailnetAddr(ip net.IP, interfaces func() ([]Interface, error), tailscaleIPs func() []net.IP) error {
	if ip == nil || !isTailnet(ip) {
		return nil
	}
	ifs, err := interfaces()
	if err != nil {
		return fmt.Errorf("cannot list the network interfaces to check that %s belongs to Tailscale: %w", ip, err)
	}
	i, held := holder(ip, ifs)
	if !held || i.tailscale() || i.Tunnel && slices.ContainsFunc(tailscaleIPs(), ip.Equal) {
		return nil
	}
	return fmt.Errorf("%s is in the Tailscale address range, but it belongs to the network interface %s, which is not Tailscale's", ip, i.Name)
}

// holder returns the interface that has the address ip; of several, the one most likely to be Tailscale's.
func holder(ip net.IP, ifs []Interface) (h Interface, ok bool) {
	for _, i := range ifs {
		if slices.ContainsFunc(i.Addrs, ip.Equal) && (!ok || i.tailscale() || i.Tunnel && !h.tailscale()) {
			h, ok = i, true
		}
	}
	return h, ok
}

// ForeignHolder returns the name of the interface that has the address ip in the Tailscale address range, if Tailscale's
// does not have it ("" also when none has it). It is for also-listen, which opens the port while other networks come and
// go, on Linux only: there, Tailscale's interface is told by its name alone. Another VPN can hand out any address.
func ForeignHolder(ip net.IP, ifs []Interface) (name string) {
	if !isTailnet(ip) {
		return ""
	}
	for _, i := range ifs {
		if slices.ContainsFunc(i.Addrs, ip.Equal) {
			if i.named() {
				return ""
			}
			name = i.Name
		}
	}
	return name
}
