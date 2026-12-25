package lannet

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtnl"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// extraKind is an interface kind accepted besides hardware, for tests in network namespaces.
var extraKind = ""

func (n *Network) check() (vpnnet.State, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	slept := netutil.Slept() // before anything else, so that what is found below is newer

	iface := n.Interface
	var c *connection
	if n.UUID != "" {
		if n.nm == nil {
			n.nm = newNMClient()
		}
		var err error
		if c, err = n.nm.active(n.UUID); err != nil {
			return vpnnet.State{}, err
		}
		switch {
		case c.wifi && !c.password:
			return vpnnet.State{}, ReasonOpenWifi
		case !c.wifi && n.Router == "":
			return vpnnet.State{}, ReasonNeedsRouter
		}
		iface = c.iface
	}
	l, err := rtnl.LinkByName(iface)
	if err != nil {
		return vpnnet.State{}, err
	}
	if l == nil {
		return vpnnet.State{}, vpnnet.ReasonMissing
	}
	now := moment{known: true, slept: slept, index: l.Index, carrier: l.CarrierChanges}
	if n.last.known && (slept-n.last.slept > netutil.SleptMargin || now.index != n.last.index || now.carrier != n.last.carrier) {
		n.doubt()
	}
	n.last = now
	wifi, err := isWifi(iface)
	switch {
	case err != nil:
		return vpnnet.State{}, err
	case c == nil && wifi:
		return vpnnet.State{}, ReasonWireless
	case c != nil && wifi != c.wifi:
		return vpnnet.State{}, vpnnet.ReasonUnknown
	case l.Type != unix.ARPHRD_ETHER || (l.Kind != "" && l.Kind != extraKind):
		return vpnnet.State{}, ReasonNotEthernet
	case !l.Up:
		return vpnnet.State{}, vpnnet.ReasonDown
	case !l.Carrier:
		return vpnnet.State{}, ReasonNoCarrier
	}
	ps, err := rtnl.Addrs(l.Index)
	if err != nil {
		return vpnnet.State{}, err
	}
	var addrs []netip.Addr
	for _, p := range ps {
		// With NetworkManager, only addresses that belong to the connection: others may be left from another network
		if c == nil || contains(c.addrs, p.Addr()) {
			addrs = append(addrs, p.Addr())
		}
	}
	a, err := pickAddr(n.Prefix, addrs)
	if err != nil {
		return vpnnet.State{}, err
	}
	if n.Router != "" {
		if err := n.checkRouter(l.Index, a); err != nil {
			return vpnnet.State{}, err
		}
	}
	return vpnnet.State{Index: l.Index, Addr: a}, nil
}

func contains(s []netip.Addr, a netip.Addr) bool {
	for _, x := range s {
		if x == a {
			return true
		}
	}
	return false
}

// isWifi reads what the kernel says about the driver. An interface that is not in sysfs is an error, not "wired".
// (A variable for tests in network namespaces, where sysfs shows the interfaces outside.)
var isWifi = func(iface string) (bool, error) {
	d := "/sys/class/net/" + iface
	if _, err := os.Stat(d); err != nil {
		return false, err
	}
	for _, f := range []string{"/phy80211", "/wireless"} {
		_, err := os.Stat(d + f)
		if err == nil {
			return true, nil
		}
		if !os.IsNotExist(err) {
			return false, err
		}
	}
	return false, nil
}

// router returns the only default router of an interface.
func router(index int, like netip.Addr) (netip.Addr, error) {
	rs, err := rtnl.Routers(index, like)
	switch {
	case err != nil:
		return netip.Addr{}, err
	case len(rs) == 0:
		return netip.Addr{}, ReasonNoRouter
	case len(rs) > 1:
		return netip.Addr{}, ReasonSeveralRouter
	}
	return rs[0], nil
}

// doubt is called when the machine may be on another network: only answers from now on count.
func (n *Network) doubt() {
	n.doubtful = time.Now()
	n.answered = time.Time{}
}

// routerSilence is how long a router that answers pings may leave them unanswered.
const routerSilence = 5 * time.Second

// checkRouter makes sure that the default router is the allowed one. There are two ways to know:
//
//   - It answers a ping. The kernel sends the ping to the hardware address that it has for the router, so the answer
//     shows that this device is still there. A router that answered and then stays silent for a few seconds is in
//     doubt: something behind the cable may have changed, which the kernel would notice only up to a minute later
//   - For routers that do not answer pings: the kernel got an answer from this hardware address recently enough
func (n *Network) checkRouter(index int, own netip.Addr) error {
	r, err := router(index, own)
	if err != nil {
		return err
	}
	for try := 0; ; try++ {
		nb, err := rtnl.NeighborOf(index, r)
		if err != nil {
			return err
		}
		if try == 0 && nb != nil && nb.MAC == n.Router {
			wait := 200 * time.Millisecond
			if !n.answered.IsZero() || time.Since(n.doubtful) < 10*time.Second {
				wait = time.Second
			}
			if echo(index, r, wait) {
				if nb, err = rtnl.NeighborOf(index, r); err != nil {
					return err
				}
				if nb != nil && nb.MAC == n.Router { // it was not replaced meanwhile
					n.answered, n.pings = time.Now(), true
					return nil
				}
			} else if !n.answered.IsZero() && time.Since(n.answered) > routerSilence {
				n.doubt()
			}
		}
		if nb == nil || !nb.Reachable {
			nudge(index, r)
		}
		// Without pings there is only the time of the confirmation: while TCP makes progress, the kernel never asks
		// again, so waiting for a change of state could take forever
		var updated time.Duration
		if nb != nil && n.pings {
			updated = nb.Updated
		}
		if nb != nil && freshRouter(nb.Confirmed, updated, time.Now(), n.doubtful) {
			if nb.MAC != n.Router {
				return ReasonRouterOther
			}
			return nil
		}
		if try == 3 {
			return ReasonRouterUnknown
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// nudge makes the kernel ask for the router's hardware address, by sending it an empty UDP packet (port 9, discard).
func nudge(index int, r netip.Addr) {
	if r.Is6() && r.IsLinkLocalUnicast() {
		r = r.WithZone(strconv.Itoa(index))
	}
	c, err := netutil.DialPacketOn(index, net.JoinHostPort(r.String(), "9"))
	if err != nil {
		return
	}
	_, _ = c.Write(nil)
	_ = c.Close()
}

// Watch reports changes: ok is false while they cannot be seen, in which case the network must not be used.
// It returns when ctx is done.
func (n *Network) Watch(ctx context.Context, changed func(ok bool)) {
	// What was before is not known: the computer may have slept or been carried elsewhere just now
	n.mu.Lock()
	n.doubt()
	n.mu.Unlock()
	var mu sync.Mutex
	var kernel, manager bool
	manager = n.UUID == ""
	set := func(b *bool, v bool) {
		mu.Lock()
		*b = v
		ok := kernel && manager
		mu.Unlock()
		changed(ok)
	}
	keep := func(b *bool, watch func(context.Context, func(), func()) error) {
		for ctx.Err() == nil {
			_ = watch(ctx, func() { set(b, true) }, func() { set(b, true) })
			set(b, false)
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
			}
		}
	}
	if n.UUID != "" {
		go keep(&manager, watchNM)
	}
	keep(&kernel, rtnl.Watch)
}
