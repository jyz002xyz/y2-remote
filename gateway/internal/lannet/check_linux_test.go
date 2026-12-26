package lannet

import (
	"bytes"
	"context"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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

		// The gateway starts: what the kernel learned earlier may be from before a sleep or from another network
		run(in + "ip link set r7 arp off")
		check("still known", nil)
		started := make(chan struct{})
		ctx2, cancel2 := context.WithCancel(t.Context())
		var once sync.Once
		go n.Watch(ctx2, func(bool) { once.Do(func() { close(started) }) })
		<-started
		check("after the start", ReasonRouterUnknown)
		cancel2()
		run(in + "ip link set r7 arp on")
		run("ip neigh flush dev eth7")
		check("confirmed after the start", nil)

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
		// Programs of this computer can tell the kernel that the router is there. That is not an answer from it
		confirm(t, l.Index, "192.168.1.1")
		if nb, err := rtnl.NeighborOf(l.Index, netip.MustParseAddr("192.168.1.1")); err != nil || nb == nil || nb.Confirmed > time.Second {
			t.Errorf("the time was not refreshed, so this tests nothing: %+v %v", nb, err)
		}
		check("only a program says so", ReasonRouterUnknown)
		run(in + "ip link set r7 address " + routerMAC)
		run(in + "ip link set r7 arp on") // it has to find this side again
		check("back", nil)

		// The new router answers pings itself once the kernel knows it
		run(in + "ip link set r7 address 02:00:5e:10:00:99")
		run("ip neigh flush dev eth7")
		check("router replaced, with pings", ReasonRouterOther)
	})
}

// confirm sends a packet with the flag that says that the neighbor is known to be there.
func confirm(t *testing.T, index int, to string) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_BINDTOIFINDEX, index); err != nil {
		t.Fatal(err)
	}
	if err := unix.Sendto(fd, []byte("x"), unix.MSG_CONFIRM, &unix.SockaddrInet4{Port: 9, Addr: netip.MustParseAddr(to).As4()}); err != nil {
		t.Fatal(err)
	}
}

// Only the answer to the very packet that was sent counts, and only from the address that it was sent to
func TestEchoMatches(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		for f, v := range map[string]string{"ping_group_range": "0 0", "icmp_echo_ignore_all": "1"} {
			if err := os.WriteFile("/proc/sys/net/ipv4/"+f, []byte(v), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		netnstest.Command(t, "ip link set lo up")
		raw := func(bind string) int {
			fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.IPPROTO_ICMP)
			if err != nil {
				t.Fatal(err)
			}
			if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: netip.MustParseAddr(bind).As4()}); err != nil {
				t.Fatal(err)
			}
			return fd
		}
		in, other := raw("127.0.0.1"), raw("127.0.0.2")
		var from, flip atomic.Int64
		go func() { // answers in place of the kernel
			b := make([]byte, 256)
			for {
				k, err := unix.Read(in, b)
				if err != nil {
					return
				}
				if k != 20+8+16 || b[20] != 8 {
					continue
				}
				p := bytes.Clone(b[20:k])
				p[0], p[2], p[3] = 0, 0, 0
				p[len(p)-1] ^= byte(flip.Load())
				var sum uint32
				for i := 0; i < len(p); i += 2 {
					sum += uint32(p[i])<<8 | uint32(p[i+1])
				}
				for sum>>16 != 0 {
					sum = sum&0xffff + sum>>16
				}
				p[2], p[3] = byte(^sum>>8), byte(^sum)
				_ = unix.Sendto(int(from.Load()), p, 0, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
			}
		}()
		for _, c := range []struct {
			what string
			from int
			flip int64
			want bool
		}{
			{"the right answer", in, 0, true},
			{"other data", in, 1, false},
			{"another sender", other, 0, false},
		} {
			from.Store(int64(c.from))
			flip.Store(c.flip)
			if got := echo(1, netip.MustParseAddr("127.0.0.1"), 300*time.Millisecond); got != c.want {
				t.Errorf("%s: %v", c.what, got)
			}
		}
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
