package rtnl

import (
	"net/netip"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netnstest"
)

// Two interfaces with the same addresses behind them must not be mixed up
func TestInterfacesApart(t *testing.T) {
	netnstest.Run(t, func(t *testing.T) {
		run := func(l string) { t.Helper(); netnstest.Command(t, l) }
		index := map[string]int{}
		for i, name := range []string{"eth7", "eth8"} {
			mac := []string{"02:00:5e:10:00:01", "02:00:5e:10:00:02"}[i]
			run("ip link add " + name + " type veth peer name peer" + name)
			run("ip link set " + name + " up")
			run("ip link set peer" + name + " up")
			run("ip addr add 192.168.1.7/24 dev " + name)
			run("ip neigh replace 192.168.1.1 lladdr " + mac + " dev " + name + " nud reachable")
			l, err := LinkByName(name)
			if err != nil || l == nil {
				t.Fatal(l, err)
			}
			index[name] = l.Index
		}
		run("ip route add default via 192.168.1.1 dev eth7 metric 1")
		run("ip route add default via 192.168.1.2 dev eth8 metric 2")
		router := netip.MustParseAddr("192.168.1.1")
		for name, want := range map[string][2]string{
			"eth7": {"192.168.1.1", "02:00:5e:10:00:01"},
			"eth8": {"192.168.1.2", "02:00:5e:10:00:02"},
		} {
			if rs, err := Routers(index[name], router); err != nil || len(rs) != 1 || rs[0].String() != want[0] {
				t.Errorf("routers of %s: %v %v", name, rs, err)
			}
			if nb, err := NeighborOf(index[name], router); err != nil || nb == nil || nb.MAC != want[1] {
				t.Errorf("neighbor on %s: %+v %v", name, nb, err)
			}
		}

		// With several next hops, it is not known which router is used
		run("ip route replace default metric 1 nexthop via 192.168.1.1 dev eth7 nexthop via 192.168.1.3 dev eth7")
		if rs, err := Routers(index["eth7"], router); err == nil {
			t.Errorf("several next hops: %v", rs)
		}
	})
}
