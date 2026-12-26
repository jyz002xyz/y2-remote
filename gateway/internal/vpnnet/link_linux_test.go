package vpnnet

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netnstest"
)

// attach uses a TUN interface as a VPN program does, until the test ends.
func attach(t *testing.T, name string) {
	t.Helper()
	fd, err := unix.Open("/dev/net/tun", os.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	r, err := unix.NewIfreq(name)
	if err != nil {
		t.Fatal(err)
	}
	r.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, r); err != nil {
		t.Fatal(err)
	}
}

// The rules on real interfaces: only WireGuard and TUN count as a VPN
func TestCheckInterfaces(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		check := func(name string) (State, error) {
			t.Helper()
			n, err := Parse("10.8.0.0/24 if:" + name)
			if err != nil {
				t.Fatal(err)
			}
			return n.Check()
		}
		run := func(l string) { t.Helper(); netnstest.Command(t, l) }
		if _, err := check("wg0"); err != ReasonMissing {
			t.Fatalf("missing: %v", err)
		}
		for name, c := range map[string]struct {
			add string
			vpn bool
		}{
			"wg0":  {"ip link add wg0 type wireguard", true},
			"tun7": {"ip tuntap add dev tun7 mode tun", true},
			"tap7": {"ip tuntap add dev tap7 mode tap", false},
			"dum7": {"ip link add dum7 type dummy", false},
			"br7":  {"ip link add br7 type bridge", false},
			"ve7":  {"ip link add ve7 type veth peer name ve8", false},
		} {
			run(c.add)
			if _, err := check(name); c.vpn && err != ReasonDown || !c.vpn && err != ReasonNotVPN {
				t.Errorf("%s (down): %v", name, err)
			}
			run("ip link set " + name + " up")
			if name == "tun7" {
				if _, err := check(name); err != ReasonDown {
					t.Errorf("%s (no program uses it): %v", name, err)
				}
				attach(t, name)
			}
			if _, err := check(name); c.vpn && err != ReasonNoAddress {
				t.Errorf("%s (no address): %v", name, err)
			}
			run("ip addr add 10.8.0.1/24 dev " + name)
			st, err := check(name)
			if !c.vpn {
				if err != ReasonNotVPN {
					t.Errorf("%s accepted: %v %v", name, st, err)
				}
				run("ip link del " + name)
				continue
			}
			if err != nil || st.Addr.String() != "10.8.0.1" || st.Index == 0 {
				t.Errorf("%s: %v %v", name, st, err)
			}
			run("ip addr add 10.8.0.9/24 dev " + name)
			if _, err := check(name); err != ReasonAmbiguous {
				t.Errorf("%s (two addresses): %v", name, err)
			}
			run("ip link del " + name)
			if _, err := check(name); err != ReasonMissing {
				t.Errorf("%s (deleted): %v", name, err)
			}
			// The same name again is another interface
			run(c.add)
			run("ip link set " + name + " up")
			if name == "tun7" {
				attach(t, name)
			}
			run("ip addr add 10.8.0.1/24 dev " + name)
			if again, err := check(name); err != nil || again == st {
				t.Errorf("%s (made again): %v %v, before %v", name, again, err, st)
			}
			run("ip link del " + name)
		}
	})
}
