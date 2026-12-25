package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lannet"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// doctor looks for reasons why the gateway would not start or could not be reached with the settings. It changes
// nothing; the ports are opened for a moment to see whether they are free.
type doctor struct {
	*report
	plan    *server.Plan
	cert    *tls.Certificate
	icePort int
	now     time.Time
	lookup  func(ctx context.Context, host string) ([]string, error)
	ufwConf string
}

func runDoctor(confErr error, d *doctor) int {
	defer func() {
		fmt.Fprintln(d.w)
		d.private()
	}()
	if confErr != nil {
		d.sayFail("The gateway would not start with these settings: %v", confErr)
		return 1
	}
	d.sayOK("The settings are accepted")
	addr := d.address()
	d.certificate()
	d.names(addr)
	if addr.IsValid() {
		d.ports(addr)
	}
	d.firewall(addr)
	if d.failed {
		return 1
	}
	return 0
}

// address returns where the gateway would listen now, and tells about the allowed network.
func (d *doctor) address() netip.Addr {
	if d.plan.Network == nil {
		a, _ := netip.AddrFromSlice(d.plan.ListenIP)
		return a.Unmap()
	}
	st, err := d.plan.Network.Check()
	if err != nil {
		var r vpnnet.Reason
		if !errors.As(err, &r) {
			r = vpnnet.ReasonUnknown
		}
		d.sayFail("The allowed network (%s) cannot be used now: %s", d.plan.Network, d.why(r))
		d.sayHint("The gateway keeps waiting for it. y2-remote-gateway networks lists the networks that are there now")
		return netip.Addr{}
	}
	d.sayOK("The allowed network is there: the gateway listens on %s", st.Addr)
	return st.Addr
}

// certificateSoon is when to warn: renewal usually happens with 30 days left.
const certificateSoon = 14 * 24 * time.Hour

func (d *doctor) certificate() {
	if d.cert == nil || d.cert.Leaf == nil {
		return
	}
	left := d.cert.Leaf.NotAfter.Sub(d.now)
	date := d.cert.Leaf.NotAfter.Local().Format(time.DateOnly)
	if left < certificateSoon {
		d.sayWarn("The certificate is valid only until %s", date)
		d.sayHint("Check that it is renewed automatically")
	} else {
		d.sayOK("The certificate is valid until %s", date)
	}
	if bad := tlscert.Uncovered(d.cert, d.hosts()); len(bad) > 0 {
		d.sayFail("The certificate is not for %s", strings.Join(bad, ", "))
		d.sayHint("Get a certificate for the names in allow-host, or correct allow-host")
	}
}

// hosts are the names that browsers open, without ports.
func (d *doctor) hosts() []string {
	var out []string
	seen := map[string]bool{}
	for _, o := range d.plan.Origins {
		h := strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://")
		if n, _, err := net.SplitHostPort(h); err == nil {
			h = n
		}
		if _, err := netip.ParseAddr(h); err != nil && h != "localhost" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

func (d *doctor) names(addr netip.Addr) {
	if d.plan.Loopback {
		return // tailscale serve or something else is in front
	}
	for _, h := range d.hosts() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		as, err := d.lookup(ctx, h)
		cancel()
		if err != nil {
			d.sayFail("The name %s cannot be found from this computer", h)
			d.sayHint("Point the name to the address of this computer in your DNS. Some routers drop names that lead to private addresses (DNS rebinding protection): allow yours there")
			continue
		}
		match := false
		for _, s := range as {
			a, err := netip.ParseAddr(s)
			match = match || (err == nil && a.Unmap() == addr)
		}
		switch {
		case !addr.IsValid():
			d.sayOK("The name %s leads to %s", h, strings.Join(as, ", "))
		case match:
			d.sayOK("The name %s leads to this computer", h)
		default:
			d.sayFail("The name %s leads to %s, but the gateway listens on %s", h, strings.Join(as, ", "), addr)
			d.sayHint("Correct the name in your DNS, and make your router always give this computer the same address")
		}
	}
}

func (d *doctor) ports(addr netip.Addr) {
	try := func(network string, port int) {
		a := net.JoinHostPort(addr.String(), strconv.Itoa(port))
		var err error
		if network == "udp" {
			var c net.PacketConn
			if c, err = netutil.ListenPacket(network, a); err == nil {
				_ = c.Close()
			}
		} else {
			var l net.Listener
			if l, err = netutil.Listen(network, a); err == nil {
				_ = l.Close()
			}
		}
		if err != nil {
			d.sayWarn("Port %d/%s is in use", port, network)
			d.sayHint("This is as it should be if the gateway is running now. If not, another program uses the port: stop it, or change listen or ice-port")
		} else {
			d.sayOK("Port %d/%s is free", port, network)
		}
	}
	try("tcp", d.plan.ListenPort)
	try("tcp", d.icePort)
	try("udp", d.icePort)
}

var ufwOn = regexp.MustCompile(`(?m)^\s*ENABLED\s*=\s*"?yes"?\s*$`)

// firewall looks only at whether ufw is on; its rules are readable by root only.
func (d *doctor) firewall(addr netip.Addr) {
	b, err := os.ReadFile(d.ufwConf)
	if err != nil || !ufwOn.Match(b) || d.plan.Loopback {
		return
	}
	d.sayWarn("The firewall ufw is on. This command cannot see its rules")
	if d.plan.Network == nil || !addr.IsValid() {
		d.sayHint("Ports %d/tcp, %d/tcp and %d/udp must be allowed", d.plan.ListenPort, d.icePort, d.icePort)
		return
	}
	d.sayHint("If devices cannot connect, allow the ports from this network only:")
	for _, p := range []struct {
		port  int
		proto string
	}{{d.plan.ListenPort, "tcp"}, {d.icePort, "tcp"}, {d.icePort, "udp"}} {
		fmt.Fprintf(d.w, "         sudo ufw allow from %s to %s port %d proto %s\n", d.plan.Network.Range(), addr, p.port, p.proto)
	}
}

// why explains a reason for which a network cannot be used.
func (r *report) why(x vpnnet.Reason) string {
	switch x {
	case vpnnet.ReasonMissing:
		return r.T("there is no such interface")
	case vpnnet.ReasonDown:
		return r.T("the interface is down")
	case vpnnet.ReasonNotVPN:
		return r.T("the interface is not a WireGuard or TUN VPN. For a LAN, use a line from y2-remote-gateway networks")
	case vpnnet.ReasonNoAddress:
		return r.T("this computer has no address in the range")
	case vpnnet.ReasonAmbiguous:
		return r.T("this computer has several addresses in the range")
	case vpnnet.ReasonUnsupported:
		return r.T("this is implemented on Linux only")
	case lannet.ReasonNoManager:
		return r.T("NetworkManager does not answer")
	case lannet.ReasonInactive:
		return r.T("this computer is not connected with that NetworkManager connection")
	case lannet.ReasonNotReady:
		return r.T("the connection is just being made or ended")
	case lannet.ReasonSeveral:
		return r.T("the connection is in use more than once")
	case lannet.ReasonConnType:
		return r.T("only Wi-Fi and Ethernet connections can be allowed")
	case lannet.ReasonOpenWifi:
		return r.T("the Wi-Fi network has no password of its own (WPA2 or WPA3 Personal), so it cannot be told from others")
	case lannet.ReasonNeedsRouter:
		return r.T("a wired network also needs router:, because the connection is used with any cable")
	case lannet.ReasonWireless:
		return r.T("Wi-Fi can only be allowed with NetworkManager")
	case lannet.ReasonNotEthernet:
		return r.T("the interface is not an Ethernet or Wi-Fi card (bridges and other virtual interfaces cannot be allowed)")
	case lannet.ReasonNoCarrier:
		return r.T("the cable or the Wi-Fi is not connected")
	case lannet.ReasonNoRouter:
		return r.T("the network has no default router, which is needed to tell wired networks apart")
	case lannet.ReasonSeveralRouter:
		return r.T("the network has several default routers")
	case lannet.ReasonRouterUnknown:
		return r.T("the router has not answered yet. Try again in a few seconds")
	case lannet.ReasonRouterOther:
		return r.T("the router is another one than in router:. This is another network, or the router was replaced")
	case lannet.ReasonOnlyItself:
		return r.T("the range of the VPN cannot be seen from here. Write the range of the whole VPN yourself, such as 10.8.0.0/24")
	case lannet.ReasonRange:
		return r.T("the address range is too wide or not private")
	}
	return r.Tf("the network could not be examined (%s)", string(x))
}
