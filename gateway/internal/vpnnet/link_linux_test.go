package vpnnet

import (
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netnstest"
)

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
			run("ip addr add 10.8.0.1/24 dev " + name)
			if again, err := check(name); err != nil || again == st {
				t.Errorf("%s (made again): %v %v, before %v", name, again, err, st)
			}
			run("ip link del " + name)
		}
	})
}
