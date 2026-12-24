package server

import (
	"fmt"
	"net"
	"strings"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
)

// Interface is a network interface as CheckTailnetAddr sees it.
type Interface struct {
	Name  string
	Addrs []net.IP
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
		e := Interface{Name: i.Name}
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
// named tailscale*, or also holds an address in Tailscale's own IPv6 range, or if tailscaleIPs (the output of
// `tailscale ip`, asked only when the interface does not tell) contains it. Loopback addresses and addresses that no
// interface holds are accepted: listening on the latter fails, and is retried, until Tailscale is up.
func CheckTailnetAddr(ip net.IP, interfaces func() ([]Interface, error), tailscaleIPs func() []net.IP) error {
	if ip == nil || !isTailnet(ip) {
		return nil
	}
	ifs, err := interfaces()
	if err != nil {
		return fmt.Errorf("cannot list the network interfaces to check that %s belongs to Tailscale: %w", ip, err)
	}
	holder := ""
	for _, i := range ifs {
		holds, tailscale := false, strings.HasPrefix(strings.ToLower(i.Name), "tailscale")
		for _, a := range i.Addrs {
			holds = holds || a.Equal(ip)
			tailscale = tailscale || netutil.IsTailnetV6(a)
		}
		if holds && tailscale {
			return nil
		}
		if holds {
			holder = i.Name
		}
	}
	if holder == "" {
		return nil
	}
	for _, a := range tailscaleIPs() {
		if a.Equal(ip) {
			return nil
		}
	}
	return fmt.Errorf("%s is in the Tailscale address range, but it belongs to the network interface %s, which is not Tailscale's", ip, holder)
}
