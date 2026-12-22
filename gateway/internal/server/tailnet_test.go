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
		{"Linux interface name", "100.64.0.5", list(Interface{"tailscale0", []net.IP{ip("100.64.0.5")}}), none, true},
		{"Windows interface name", "100.64.0.5", list(Interface{"Tailscale", []net.IP{ip("100.64.0.5")}}), none, true},
		{"macOS: Tailscale's IPv6 address on the same interface", "100.64.0.5",
			list(Interface{"utun4", []net.IP{ip("100.64.0.5"), ip("fd7a:115c:a1e0::5")}}), none, true},
		{"only the tailscale command knows", "100.64.0.5", list(Interface{"utun4", []net.IP{ip("100.64.0.5")}}),
			func() []net.IP { return []net.IP{ip("100.64.0.5")} }, true},
		{"another network", "100.64.0.5", list(eth), none, false},
		{"another network while Tailscale has a different address", "100.64.0.5",
			list(eth, Interface{"tailscale0", []net.IP{ip("100.64.0.9"), ip("fd7a:115c:a1e0::9")}}),
			func() []net.IP { return []net.IP{ip("100.64.0.9")} }, false},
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
