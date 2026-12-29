package server

import (
	"errors"
	"net"
	"testing"
)

func TestCheckTailnetAddr(t *testing.T) {
	ip := net.ParseIP
	eth := Interface{Name: "eth0", Addrs: []net.IP{ip("192.0.2.5"), ip("100.64.0.5")}}
	list := func(ifs ...Interface) func() ([]Interface, error) {
		return func() ([]Interface, error) { return ifs, nil }
	}
	none := func() []net.IP { return nil }
	cases := []struct {
		name string
		ip   string
		ifs  func() ([]Interface, error)
		cli  func() []net.IP
		ok   bool
	}{
		{"Linux interface name", "100.64.0.5", list(Interface{"tailscale0", []net.IP{ip("100.64.0.5")}, true}), none, true},
		{"Windows interface name", "100.64.0.5", list(Interface{"Tailscale", []net.IP{ip("100.64.0.5")}, true}), none, true},
		{"macOS: Tailscale's IPv6 address on the same interface", "100.64.0.5",
			list(Interface{"utun4", []net.IP{ip("100.64.0.5"), ip("fd7a:115c:a1e0::5")}, true}), none, true},
		{"only the tailscale command knows", "100.64.0.5", list(Interface{"utun4", []net.IP{ip("100.64.0.5")}, true}),
			func() []net.IP { return []net.IP{ip("100.64.0.5")} }, true},
		{"another network", "100.64.0.5", list(eth), none, false},
		{"another network while Tailscale has a different address", "100.64.0.5",
			list(eth, Interface{"tailscale0", []net.IP{ip("100.64.0.9"), ip("fd7a:115c:a1e0::9")}, true}),
			func() []net.IP { return []net.IP{ip("100.64.0.9")} }, false},
		{"another network that announces Tailscale's IPv6 range too", "100.64.0.5",
			list(Interface{"eth0", []net.IP{ip("100.64.0.5"), ip("fd7a:115c:a1e0::5")}, false}), none, false},
		{"another network, and the stopped Tailscale still tells its address", "100.64.0.5", list(eth),
			func() []net.IP { return []net.IP{ip("100.64.0.5")} }, false},
		{"another tunnel", "100.64.0.5", list(Interface{"ppp0", []net.IP{ip("100.64.0.5")}, true}), none, false},
		{"on both", "100.64.0.5", list(Interface{"tailscale0", []net.IP{ip("100.64.0.5")}, true}, eth), none, true},
		{"on both, the other way round", "100.64.0.5", list(eth, Interface{"tailscale0", []net.IP{ip("100.64.0.5")}, true}), none, true},
		{"on no interface yet", "100.64.0.7", list(eth), none, true},
		{"loopback", "127.0.0.1", func() ([]Interface, error) { return nil, errors.New("not asked") }, none, true},
		{"the interfaces cannot be listed", "100.64.0.5", func() ([]Interface, error) { return nil, errors.New("x") }, none, false},
	}
	for _, c := range cases {
		if err := CheckTailnetAddr(ip(c.ip), c.ifs, c.cli); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if err := CheckTailnetAddr(nil, list(eth), none); err != nil {
		t.Errorf("no address: %v", err)
	}

	// also-listen: only the interface with Tailscale's name counts
	a := []net.IP{ip("100.64.0.5"), ip("fd7a:115c:a1e0::5")}
	ts, tun := Interface{"tailscale0", a, true}, Interface{"tun0", a, true}
	for _, c := range []struct {
		name string
		ip   string
		ifs  []Interface
		want string
	}{
		{"another network", "100.64.0.5", []Interface{eth}, "eth0"},
		{"Tailscale", "100.64.0.5", []Interface{ts}, ""},
		{"both, one way round", "100.64.0.5", []Interface{eth, ts, tun}, ""},
		{"both, the other way round", "100.64.0.5", []Interface{tun, ts, eth}, ""},
		{"another VPN", "100.64.0.5", []Interface{tun}, "tun0"},
		{"another VPN, IPv6", "fd7a:115c:a1e0::5", []Interface{tun}, "tun0"},
		{"another VPN, while Tailscale has no address", "100.64.0.5", []Interface{{"tailscale0", nil, true}, tun}, "tun0"},
		{"on no interface now", "100.64.0.7", []Interface{eth}, ""},
		{"not in the range", "192.0.2.5", []Interface{eth}, ""},
		{"no list", "100.64.0.5", nil, ""},
	} {
		if got := ForeignHolder(ip(c.ip), c.ifs); got != c.want {
			t.Errorf("held by another network, %s: %q", c.name, got)
		}
	}
}

func TestSystemInterfaces(t *testing.T) {
	ifs, err := SystemInterfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		for _, a := range i.Addrs {
			if a.IsLoopback() {
				return
			}
		}
	}
	t.Fatalf("no loopback address in %v", ifs)
}
