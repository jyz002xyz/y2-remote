// Package lannet decides whether the LAN allowed by the allow-network setting is the one this machine is connected to,
// and with which address (docs/ARCHITECTURE.md). The same private address ranges are used by homes, offices and cafes, so
// a range alone never allows anything:
//
//   - nm:<uuid> names a NetworkManager connection. A Wi-Fi connection with a password only comes up on a network that
//     knows the password; one without a password is refused. A wired connection comes up on any cable, so it also needs
//   - router:<mac>, the hardware address of the default router. It can be forged: it guards against listening on the
//     wrong network by accident, not against someone who imitates the right one
//   - if:<interface> with router:<mac> is for wired machines without NetworkManager
//
// Everything that cannot be confirmed counts as "not there".
package lannet

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// Network is a parsed allow-network value for a LAN. Exactly one of UUID and Interface is set.
type Network struct {
	Prefix    netip.Prefix
	UUID      string // NetworkManager connection
	Interface string
	Router    string // hardware address, lower case with colons; may be empty with UUID (Wi-Fi)

	mu       sync.Mutex
	nm       *nmClient // kept between checks
	last     moment    // as of the last check
	doubtful time.Time // when a check noticed that the machine may be somewhere else; older answers do not count
	answered time.Time // when the router last answered a ping (zero if it did not since doubtful)
	pings    bool      // the router has answered a ping before
}

// moment is what changes when the machine may have been moved to another network.
type moment struct {
	known   bool
	slept   time.Duration // total time asleep
	index   int           // of the interface
	carrier uint32        // how often it was connected or disconnected
}

func (n *Network) String() string {
	s := n.Prefix.String()
	if n.UUID != "" {
		s += " nm:" + n.UUID
	} else {
		s += " if:" + n.Interface
	}
	if n.Router != "" {
		s += " router:" + n.Router
	}
	return s
}

// Range returns the addresses of this machine and of its peers in the network.
func (n *Network) Range() netip.Prefix { return n.Prefix }

// Reasons in addition to those of vpnnet
const (
	ReasonNoManager     vpnnet.Reason = "networkmanager_unavailable"
	ReasonInactive      vpnnet.Reason = "connection_inactive"
	ReasonNotReady      vpnnet.Reason = "connection_not_ready"
	ReasonSeveral       vpnnet.Reason = "several_connections"
	ReasonConnType      vpnnet.Reason = "connection_type_unsupported"  // neither Wi-Fi nor Ethernet
	ReasonOpenWifi      vpnnet.Reason = "wifi_without_shared_password" // no password, or a kind that does not identify the network
	ReasonNeedsRouter   vpnnet.Reason = "wired_needs_router"
	ReasonWireless      vpnnet.Reason = "wifi_needs_networkmanager"
	ReasonNotEthernet   vpnnet.Reason = "interface_not_ethernet"
	ReasonNoCarrier     vpnnet.Reason = "no_carrier"
	ReasonNoRouter      vpnnet.Reason = "no_router"
	ReasonSeveralRouter vpnnet.Reason = "several_routers"
	ReasonRouterUnknown vpnnet.Reason = "router_not_confirmed"
	ReasonRouterOther   vpnnet.Reason = "router_differs"
)

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// Parse parses a value such as "192.168.1.0/24 nm:<uuid>", with router:<mac> for wired networks.
func Parse(s string) (*Network, error) {
	f := strings.Fields(s)
	if len(f) < 2 {
		return nil, fmt.Errorf("allow-network must be a range and what identifies the network, such as 10.8.0.0/24 if:wg0; y2-remote-gateway networks prints it (given: %q)", s)
	}
	p, err := vpnnet.ParseRange(f[0])
	if err != nil {
		return nil, err
	}
	n := &Network{Prefix: p}
	for _, w := range f[1:] {
		k, v, _ := strings.Cut(w, ":")
		var to *string
		switch k {
		case "nm":
			to = &n.UUID
			if v = strings.ToLower(v); !uuidRE.MatchString(v) {
				return nil, fmt.Errorf("allow-network: nm: needs the UUID of a NetworkManager connection (given: %q)", w)
			}
		case "if":
			to = &n.Interface
			if err := vpnnet.CheckName(v); err != nil {
				return nil, err
			}
		case "router":
			to = &n.Router
			m, err := net.ParseMAC(v)
			if err != nil || len(m) != 6 || m[0]&1 != 0 || m.String() == "00:00:00:00:00:00" {
				return nil, fmt.Errorf("allow-network: router: needs a hardware address such as 02:00:5e:10:00:01 (given: %q)", w)
			}
			v = m.String()
		default:
			return nil, fmt.Errorf("allow-network: unknown word %q (nm:, if: and router: are known)", w)
		}
		if *to != "" {
			return nil, fmt.Errorf("allow-network: %s: is given twice", k)
		}
		*to = v
	}
	switch {
	case n.UUID != "" && n.Interface != "":
		return nil, errors.New("allow-network: give either nm: or if:, not both")
	case n.UUID == "" && n.Interface == "":
		return nil, errors.New("allow-network: router: alone does not identify a network; add nm:<uuid> (or if:<interface> without NetworkManager)")
	case n.UUID == "" && n.Router == "":
		return nil, errors.New("allow-network: if: alone is for VPN interfaces; a LAN also needs router:<hardware address>")
	}
	return n, nil
}

// Check looks for the network. The error is a vpnnet.Reason; anything unexpected is vpnnet.ReasonUnknown.
func (n *Network) Check() (vpnnet.State, error) {
	st, err := n.check()
	if err != nil {
		var r vpnnet.Reason
		if !errors.As(err, &r) {
			r = vpnnet.ReasonUnknown
		}
		return vpnnet.State{}, r
	}
	return st, nil
}

// connection is an active NetworkManager connection.
type connection struct {
	wifi     bool
	iface    string
	password bool // Wi-Fi: only a network that knows the password gets connected
	addrs    []netip.Addr
}

// pickAddr returns the only address in the range.
func pickAddr(p netip.Prefix, have []netip.Addr) (netip.Addr, error) {
	var out netip.Addr
	for _, a := range have {
		if a = a.Unmap().WithZone(""); !p.Contains(a) || a == out {
			continue
		}
		if out.IsValid() {
			return netip.Addr{}, vpnnet.ReasonAmbiguous
		}
		out = a
	}
	if !out.IsValid() {
		return netip.Addr{}, vpnnet.ReasonNoAddress
	}
	return out, nil
}

// routerMaxAge is how old the router's last answer may be. The kernel asks again after 15 to 45 seconds when there is
// traffic (which nudge makes sure of), waits 5 seconds and tries 3 times.
const routerMaxAge = 58 * time.Second

// freshRouter tells whether an answer from the router, confirmed ago, still counts. After a sleep or a disconnection
// only answers since then do: the machine may have been carried elsewhere. The state of the kernel's entry must then
// also have changed since (updated ago; 0 to leave this out), because programs of this machine refresh the other time.
func freshRouter(confirmed, updated time.Duration, now, doubtful time.Time) bool {
	if confirmed > routerMaxAge {
		return false
	}
	return doubtful.IsZero() || max(confirmed, updated) < now.Sub(doubtful)
}
