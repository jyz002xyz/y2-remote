// Package vpnnet decides whether the VPN network allowed by the allow-network setting is present on this machine, and
// with which address (docs/ARCHITECTURE.md). Only when that is certain does the gateway listen on it.
package vpnnet

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// Network is a parsed allow-network value: "<range> if:<interface>", such as "10.8.0.0/24 if:wg0".
type Network struct {
	Prefix    netip.Prefix // addresses of this machine and of its peers in the VPN
	Interface string
}

func (n Network) String() string { return n.Prefix.String() + " if:" + n.Interface }

// State is where to listen: the interface (by index, which a new interface of the same name does not get) and this
// machine's address on it.
type State struct {
	Index int
	Addr  netip.Addr
}

// Reason is why the network cannot be used now. It is a single word, as written to the logs.
type Reason string

func (r Reason) Error() string { return string(r) }

const (
	ReasonMissing     Reason = "interface_missing"
	ReasonDown        Reason = "interface_down"
	ReasonNotVPN      Reason = "interface_not_vpn" // not a WireGuard or TUN interface
	ReasonNoAddress   Reason = "no_address"        // no address of the interface is in the range
	ReasonAmbiguous   Reason = "several_addresses" // more than one is
	ReasonUnknown     Reason = "check_failed"      // the operating system did not tell
	ReasonUnsupported Reason = "unsupported_os"
)

// ErrUnsupported is returned by Check where VPN networks are not implemented.
var ErrUnsupported error = ReasonUnsupported

var private = []netip.Prefix{
	netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fc00::/7"),
}

// The widest ranges accepted
const (
	minBits4 = 16
	minBits6 = 48
)

// Parse parses an allow-network value. The range must be private and not wider than /16 (IPv4) or /48 (IPv6), and the
// interface is always required: the same private ranges are used by many networks.
func Parse(s string) (Network, error) {
	f := strings.Fields(s)
	if len(f) != 2 || !strings.HasPrefix(f[1], "if:") {
		return Network{}, fmt.Errorf("allow-network must be a range and a VPN interface, such as 10.8.0.0/24 if:wg0 (given: %q)", s)
	}
	p, err := ParseRange(f[0])
	if err != nil {
		return Network{}, err
	}
	name := strings.TrimPrefix(f[1], "if:")
	if err := CheckName(name); err != nil {
		return Network{}, err
	}
	return Network{Prefix: p, Interface: name}, nil
}

// Range returns the addresses of this machine and of its peers in the network.
func (n Network) Range() netip.Prefix { return n.Prefix }

// ParseRange parses the range of an allow-network value.
func ParseRange(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("allow-network: %q is not an address range such as 10.8.0.0/24", s)
	}
	if p != p.Masked() {
		return netip.Prefix{}, fmt.Errorf("allow-network: %s has bits set after the prefix length (did you mean %s?)", p, p.Masked())
	}
	ok := false
	for _, r := range private {
		ok = ok || (r.Contains(p.Addr()) && p.Bits() >= r.Bits())
	}
	if !ok {
		return netip.Prefix{}, fmt.Errorf("allow-network: %s is not in a private range (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, fc00::/7)", p)
	}
	widest := minBits4
	if p.Addr().Is6() {
		widest = minBits6
	}
	if p.Bits() < widest {
		return netip.Prefix{}, fmt.Errorf("allow-network: %s is too wide (at most /%d)", p, widest)
	}
	return p, nil
}

// CheckName accepts the interface names that Linux allows, without the characters that would be odd in a log.
func CheckName(s string) error {
	bad := s == "" || len(s) > 15 || s == "." || s == ".."
	for _, c := range s {
		bad = bad || c <= ' ' || c > '~' || strings.ContainsRune(`/:"\%`, c)
	}
	if bad {
		return fmt.Errorf("allow-network: %q is not an interface name", s)
	}
	return nil
}

// link is what the check needs to know about an interface.
type link struct {
	index  int
	up     bool
	tunnel bool // WireGuard or TUN
	addrs  []netip.Addr
}

// choose applies the rules to the interface (nil: there is none with the name).
func (n Network) choose(l *link) (State, error) {
	switch {
	case l == nil:
		return State{}, ReasonMissing
	case !l.tunnel:
		return State{}, ReasonNotVPN
	case !l.up:
		return State{}, ReasonDown
	}
	st := State{Index: l.index}
	for _, a := range l.addrs {
		a = a.Unmap().WithZone("")
		if !n.Prefix.Contains(a) || a == st.Addr {
			continue
		}
		if st.Addr.IsValid() {
			return State{}, ReasonAmbiguous
		}
		st.Addr = a
	}
	if !st.Addr.IsValid() {
		return State{}, ReasonNoAddress
	}
	return st, nil
}

// Check looks for the network. The error is a Reason; anything unexpected is ReasonUnknown.
func (n Network) Check() (State, error) {
	l, err := findLink(n.Interface)
	if err != nil {
		var r Reason
		if errors.As(err, &r) {
			return State{}, r
		}
		return State{}, ReasonUnknown
	}
	return n.choose(l)
}
