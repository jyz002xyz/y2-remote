package vpnnet

import (
	"net/netip"
	"testing"
)

func TestParse(t *testing.T) {
	for _, s := range []string{
		"10.8.0.0/24 if:wg0", "  10.8.0.0/16   if:tun0 ", "192.168.7.4/32 if:wg-home", "100.64.0.0/16 if:wg0",
		"fd12:3456:789a::/48 if:wg0", "172.31.0.0/16 if:wg0",
	} {
		if _, err := Parse(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{
		"", "10.8.0.0/24", "if:wg0", "if:wg0 10.8.0.0/24", "10.8.0.0/24 wg0", "10.8.0.0/24 if:", "10.8.0.0/24 if:wg0 if:wg1",
		"10.8.0.0/24 nm:x", "10.8.0.0 if:wg0", "10.8.0.1/24 if:wg0", // not a range; bits after the prefix
		"10.0.0.0/8 if:wg0", "10.8.0.0/15 if:wg0", "fd00::/47 if:wg0", // too wide
		"0.0.0.0/0 if:wg0", "::/0 if:wg0", "8.8.8.0/24 if:wg0", "172.32.0.0/16 if:wg0", "2001:db8::/64 if:wg0", // not private
		"fe80::/64 if:wg0", "169.254.0.0/16 if:wg0", "127.0.0.0/16 if:lo", "::ffff:10.8.0.0/120 if:wg0",
		"10.8.0.0/24 if:../wg0", "10.8.0.0/24 if:averylonginterface", "10.8.0.0/24 if:wg\x07", "10.8.0.0/24 if:wg%d",
	} {
		if n, err := Parse(s); err == nil {
			t.Errorf("%q accepted as %v", s, n)
		}
	}
}

func TestChoose(t *testing.T) {
	n, err := Parse("10.8.0.0/24 if:wg0")
	if err != nil {
		t.Fatal(err)
	}
	ips := func(s ...string) (out []netip.Addr) {
		for _, a := range s {
			out = append(out, netip.MustParseAddr(a))
		}
		return
	}
	for _, c := range []struct {
		name string
		l    *link
		addr string
		want Reason
	}{
		{"present", &link{index: 5, up: true, tunnel: true, addrs: ips("fe80::1", "192.168.1.2", "::ffff:10.8.0.1")}, "10.8.0.1", ""},
		{"missing", nil, "", ReasonMissing},
		{"down", &link{index: 5, tunnel: true, addrs: ips("10.8.0.1")}, "", ReasonDown},
		{"not a VPN", &link{index: 5, up: true, addrs: ips("10.8.0.1")}, "", ReasonNotVPN},
		{"other address", &link{index: 5, up: true, tunnel: true, addrs: ips("10.8.1.1")}, "", ReasonNoAddress},
		{"no address", &link{index: 5, up: true, tunnel: true}, "", ReasonNoAddress},
		{"two addresses", &link{index: 5, up: true, tunnel: true, addrs: ips("10.8.0.1", "10.8.0.2")}, "", ReasonAmbiguous},
	} {
		st, err := n.choose(c.l)
		if c.want != "" {
			if err != c.want || st != (State{}) {
				t.Errorf("%s: %v %v", c.name, st, err)
			}
		} else if err != nil || st.Index != 5 || st.Addr.String() != c.addr {
			t.Errorf("%s: %v %v", c.name, st, err)
		}
	}
}
