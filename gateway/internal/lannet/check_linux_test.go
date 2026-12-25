package lannet

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netnstest"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtnl"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

func TestIsWifi(t *testing.T) {
	if w, err := isWifi("lo"); w || err != nil {
		t.Error(w, err)
	}
	if _, err := isWifi("nosuchif"); err == nil {
		t.Error("an interface that is not there counts as wired")
	}
}

const routerMAC = "02:00:5e:10:00:01"

// The rules for a wired network on real interfaces, with a router in another namespace
func TestCheckWired(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		run := func(l string) { t.Helper(); netnstest.Command(t, l) }
		wifi := false
		isWifi = func(string) (bool, error) { return wifi, nil } // sysfs shows the namespace outside
		other := exec.Command("unshare", "-n", "sleep", "60")
		if err := other.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
		pid := other.Process.Pid
		own, _ := os.Readlink("/proc/self/ns/net")
		for i := 0; ; i++ {
			if ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", pid)); err == nil && ns != own {
				break
			}
			if i > 500 {
				t.Fatal("no namespace")
			}
			time.Sleep(10 * time.Millisecond)
		}
		in := fmt.Sprintf("nsenter -t %d -n ", pid)
		run(fmt.Sprintf("ip link add eth7 type veth peer name r7 netns %d", pid))
		run(in + "ip link set r7 address " + routerMAC)
		run(in + "ip addr add 192.168.1.1/24 dev r7")
		run(in + "ip link set r7 up")

		n, err := Parse("192.168.1.0/24 if:eth7 router:" + routerMAC)
		if err != nil {
			t.Fatal(err)
		}
		check := func(what string, want error) vpnnet.State {
			t.Helper()
			st, err := n.Check()
			if err != want {
				t.Errorf("%s: %v %v, want %v", what, st, err, want)
			}
			return st
		}
		// The kernel reports a new connection after up to a second
		connected := func() {
			t.Helper()
			for i := 0; ; i++ {
				if l, err := rtnl.LinkByName("eth7"); err == nil && l != nil && l.Carrier {
					return
				}
				if i > 300 {
					t.Fatal("no carrier")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		check("virtual", ReasonNotEthernet)
		extraKind = "veth"
		check("down", vpnnet.ReasonDown)
		run("ip link set eth7 up")
		connected()
		check("no address", vpnnet.ReasonNoAddress)
		run("ip addr add 192.168.1.7/24 dev eth7")
		check("no router", ReasonNoRouter)
		run("ip route add default via 192.168.1.1 dev eth7")
		st := check("complete", nil)
		if st.Addr.String() != "192.168.1.7" || st.Index == 0 {
			t.Fatal(st)
		}
		wifi = true
		check("Wi-Fi without NetworkManager", ReasonWireless)
		wifi = false
		run("ip addr add 192.168.1.8/24 dev eth7")
		check("two addresses", vpnnet.ReasonAmbiguous)
		run("ip addr del 192.168.1.8/24 dev eth7")
		run("ip route add default via 192.168.1.9 dev eth7 metric 9")
		check("two routers", ReasonSeveralRouter)
		run("ip route del default via 192.168.1.9 dev eth7 metric 9")
		check("one router again", nil)

		// An entry made by hand says nothing about the network
		run("ip neigh replace 192.168.1.1 lladdr " + routerMAC + " dev eth7 nud permanent")
		check("static entry", ReasonRouterUnknown)
		run("ip neigh del 192.168.1.1 dev eth7")
		check("asked again", nil)

		// The cable goes to another network that uses the same addresses. The kernel forgets the router with the link
		var seen atomic.Int64
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go n.Watch(ctx, func(bool) { seen.Add(1) })
		for i := 0; seen.Load() == 0 && i < 300; i++ {
			time.Sleep(10 * time.Millisecond)
		}
		before := seen.Load()
		run(in + "ip link set r7 down")
		check("unplugged", ReasonNoCarrier)
		for i := 0; seen.Load() == before; i++ {
			if i > 300 {
				t.Fatal("the change was not reported")
			}
			time.Sleep(10 * time.Millisecond)
		}
		run(in + "ip link set r7 address 02:00:5e:10:00:99")
		run(in + "ip link set r7 up")
		connected()
		run("ip route replace default via 192.168.1.1 dev eth7") // (it went with the link)
		check("another network", ReasonRouterOther)

		// Home again
		run(in + "ip link set r7 down")
		check("unplugged again", ReasonNoCarrier)
		run(in + "ip link set r7 address " + routerMAC)
		run(in + "ip link set r7 up")
		connected()
		run("ip route replace default via 192.168.1.1 dev eth7")
		confirmed := func(what string) { // the other side may need a moment before it answers
			t.Helper()
			for i := 0; i < 20; i++ {
				if _, err := n.Check(); err == nil {
					break
				}
				run("ip neigh flush dev eth7")
			}
			check(what, nil)
		}
		confirmed("home again")

		// Unplugged so shortly that the kernel keeps what it knew: the router has to answer again
		run(in + "ip link set r7 arp off") // it does not
		check("still known", nil)
		n.last.carrier -= 2
		check("after a short disconnection", ReasonRouterUnknown)
		l, _ := rtnl.LinkByName("eth7")
		if nb, err := rtnl.NeighborOf(l.Index, netip.MustParseAddr("192.168.1.1")); err != nil || nb == nil || nb.MAC != routerMAC {
			t.Errorf("the kernel forgot the router, so this tests nothing: %+v %v", nb, err)
		}
		count := l.CarrierChanges
		run(in + "ip link set r7 down")
		run(in + "ip link set r7 up")
		if l, _ = rtnl.LinkByName("eth7"); l.CarrierChanges < count+2 {
			t.Errorf("a short disconnection was not counted: %d, then %d", count, l.CarrierChanges)
		}
		connected()
		run("ip route replace default via 192.168.1.1 dev eth7")
		run(in + "ip link set r7 arp on")
		confirmed("after the disconnection")

		// The computer sleeps: the same
		run(in + "ip link set r7 arp off")
		check("still known", nil)
		n.last.slept -= 10 * netutil.SleptMargin
		check("after waking up", ReasonRouterUnknown)
		run(in + "ip link set r7 arp on")
		run("ip neigh flush dev eth7")
		check("confirmed after waking up", nil)

		// The router is replaced without the link going down
		run(in + "ip link set r7 address 02:00:5e:10:00:99")
		run("ip neigh flush dev eth7")
		check("router replaced", ReasonRouterOther)

		// From here on with pings, which new namespaces do not allow at first
		if n.answered != (time.Time{}) {
			t.Fatal("a ping was answered before")
		}
		if err := os.WriteFile("/proc/sys/net/ipv4/ping_group_range", []byte("0 0"), 0o600); err != nil {
			t.Fatal(err)
		}
		run(in + "ip link set r7 address " + routerMAC)
		run("ip neigh flush dev eth7")
		confirmed("home with pings")
		check("the router answers", nil)
		if n.answered.IsZero() {
			t.Fatal("no answer to the ping")
		}

		// After a sleep the answer to a ping is enough
		run(in + "ip link set r7 arp off")
		n.last.slept -= 10 * netutil.SleptMargin
		check("after waking up, with pings", nil)

		// Something behind the cable changes. The kernel still believes in the old router
		run(in + "ip link set r7 address 02:00:5e:10:00:99")
		check("a lost ping", nil)
		n.answered = n.answered.Add(-routerSilence)
		check("silent for too long", ReasonRouterUnknown)
		if nb, err := rtnl.NeighborOf(l.Index, netip.MustParseAddr("192.168.1.1")); err != nil || nb == nil || nb.MAC != routerMAC {
			t.Errorf("the kernel noticed the change by itself, so this tests nothing: %+v %v", nb, err)
		}
		check("still silent", ReasonRouterUnknown)
		run(in + "ip link set r7 address " + routerMAC)
		run(in + "ip link set r7 arp on") // it has to find this side again
		check("back", nil)

		// The new router answers pings itself once the kernel knows it
		run(in + "ip link set r7 address 02:00:5e:10:00:99")
		run("ip neigh flush dev eth7")
		check("router replaced, with pings", ReasonRouterOther)
	})
}

func TestEcho(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		if err := os.WriteFile("/proc/sys/net/ipv4/ping_group_range", []byte("0 0"), 0o600); err != nil {
			t.Fatal(err)
		}
		netnstest.Command(t, "ip link set lo up")
		netnstest.Command(t, "ip link add eth7 type dummy")
		for _, a := range []string{"127.0.0.1", "::1"} {
			if !echo(1, netip.MustParseAddr(a), time.Second) {
				t.Errorf("no answer from %s", a)
			}
			if echo(2, netip.MustParseAddr(a), 50*time.Millisecond) {
				t.Errorf("an answer from %s through another interface", a)
			}
		}
	})
}

// With NetworkManager: what it says and what the kernel says must fit together
func TestCheckWithNetworkManager(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		run := func(l string) { t.Helper(); netnstest.Command(t, l) }
		wifi := true
		isWifi = func(string) (bool, error) { return wifi, nil }
		extraKind = "veth"
		run("ip link add wlan7 type veth peer name ap7")
		run("ip link set wlan7 up")
		run("ip link set ap7 up")
		run("ip addr add 192.168.1.7/24 dev wlan7")
		start := testBus(t)
		f := newFakeNM(t, start(), "wlan7")
		n, err := Parse("192.168.1.0/24 nm:" + testUUID)
		if err != nil {
			t.Fatal(err)
		}
		check := func(what string, want error) {
			t.Helper()
			if st, err := n.Check(); err != want || (want == nil && st.Addr.String() != "192.168.1.7") {
				t.Errorf("%s: %v %v, want %v", what, st, err, want)
			}
		}
		check("Wi-Fi with a password", nil)
		f.mu.Lock()
		f.applied[typeWifi+"-security"] = nil
		f.mu.Unlock()
		check("open Wi-Fi", ReasonOpenWifi)
		f.reset("wlan7")
		wifi = false
		check("the kernel says wired", vpnnet.ReasonUnknown)
		wifi = true
		f.reset("wlan8")
		check("an interface that is not there", vpnnet.ReasonMissing)
		f.reset("wlan7")
		// An address that is not from the connection: left from the last network, or added by hand
		run("ip addr del 192.168.1.7/24 dev wlan7")
		run("ip addr add 192.168.1.50/24 dev wlan7")
		check("a foreign address", vpnnet.ReasonNoAddress)
		run("ip addr add 192.168.1.7/24 dev wlan7")
		check("both", nil)
		// Wired: only with router:
		f.mu.Lock()
		f.wired()
		f.mu.Unlock()
		wifi = false
		check("wired", ReasonNeedsRouter)
		n.Router = routerMAC
		check("wired, no router", ReasonNoRouter)
	})
}
