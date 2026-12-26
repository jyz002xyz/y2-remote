package lannet

import (
	"context"
	"net/netip"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtnl"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// List returns the networks this machine is connected to now, with the line that would allow each of them. Whether a
// line works is decided by the same check as when the gateway runs. managed tells whether NetworkManager answered.
func List() (out []Candidate, managed bool, err error) {
	links, err := rtnl.Links()
	if err != nil {
		return nil, false, err
	}
	type named struct {
		uuid, name string
		c          *connection
	}
	conns := map[string]named{} // by interface
	nm := newNMClient()
	managed = nm.do(func(ctx context.Context, b *nmBus) error {
		all, err := b.activeConns(ctx)
		if err != nil {
			return err
		}
		for p, m := range all {
			c, err := b.connection(ctx, p, m)
			if err != nil {
				continue // of another kind, or not completely up
			}
			u, _ := get[string](m, "Uuid")
			n, _ := get[string](m, "Id")
			conns[c.iface] = named{u, n, c}
		}
		return nil
	}) == nil

	for _, l := range links {
		if !l.Up {
			continue
		}
		c := Candidate{Interface: l.Name}
		tail := ""
		nc, hasConn := conns[l.Name]
		switch {
		case l.Type == unix.ARPHRD_NONE && (l.Kind == "wireguard" || l.Kind == "tun"):
			c.Kind, tail = KindVPN, " if:"+l.Name
		case l.Type != unix.ARPHRD_ETHER || l.Kind != "":
			continue
		case hasConn:
			c.Kind, c.Name, tail = KindWired, nc.name, " nm:"+nc.uuid
			if nc.c.wifi {
				c.Kind = KindWifi
			}
		default:
			c.Kind, tail = KindWired, " if:"+l.Name
			if w, err := isWifi(l.Name); err != nil || w {
				c.Kind = KindWifi
			}
		}
		addrs, err := rtnl.Addrs(l.Index)
		if err != nil {
			return nil, managed, err
		}
		for _, a := range addrs {
			if !a.Addr().IsPrivate() || netutil.IsTailnet(a.Addr().AsSlice()) || (hasConn && !slices.Contains(nc.c.addrs, a.Addr())) {
				continue
			}
			c := c
			c.Address = a.Addr()
			c.Line = a.Masked().String() + tail
			if a.IsSingleIP() && c.Kind == KindVPN {
				c.Problem = ReasonOnlyItself
			} else if c.Kind == KindWired {
				r, err := routerOf(l.Index, a.Addr())
				if err != nil {
					c.Problem = reason(err)
				} else {
					c.Line += " router:" + r
				}
			}
			if c.Problem == "" {
				c.Problem = try(c)
			}
			// One line per range. IPv6 ranges are shown only if there is nothing else: browsers use IPv4 here
			if slices.ContainsFunc(out, func(o Candidate) bool {
				return o.Interface == c.Interface && (o.Line == c.Line || (o.Address.Is4() && c.Address.Is6()))
			}) {
				continue
			}
			out = append(out, c)
		}
	}
	return out, managed, nil
}

// try checks the line as the gateway would.
func try(c Candidate) vpnnet.Reason {
	var err error
	if c.Kind == KindVPN {
		var n vpnnet.Network
		if n, err = vpnnet.Parse(c.Line); err == nil {
			_, err = n.Check()
		}
	} else if c.Kind == KindWifi && c.Name == "" {
		return ReasonWireless // there is no line without NetworkManager
	} else {
		var n *Network
		if n, err = Parse(c.Line); err == nil {
			_, err = n.Check()
		} else {
			return ReasonRange
		}
	}
	return reason(err)
}

// routerOf returns the hardware address of the default router.
func routerOf(index int, own netip.Addr) (string, error) {
	r, err := router(index, own)
	if err != nil {
		return "", err
	}
	nudge(index, r)
	nb, err := rtnl.NeighborOf(index, r)
	if err != nil {
		return "", err
	}
	if nb == nil {
		return "", ReasonRouterUnknown
	}
	return nb.MAC, nil
}
