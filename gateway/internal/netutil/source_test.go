package netutil

import (
	"net/netip"
	"testing"
)

func TestSource(t *testing.T) {
	vpn := netip.MustParsePrefix("fd00:1234::/64")
	for addr, want := range map[string]string{
		"127.0.0.1:5555":                  LoopbackSource,
		"[::1]:5555":                      LoopbackSource,
		"[::ffff:127.0.0.1]:5555":         LoopbackSource,
		"100.100.10.20:4444":              "100.100.10.20",
		"[::ffff:100.100.10.20]:4444":     "100.100.10.20",
		"192.168.1.5:4444":                "192.168.1.5",
		"[fd7a:115c:a1e0::1]:1":           "fd7a:115c:a1e0::1", // each device of the tailnet
		"[fd7a:115c:a1e0::2]:1":           "fd7a:115c:a1e0::2",
		"[fd00:1234::10]:1":               "fd00:1234::10", // each device of the VPN
		"[fd00:1234::66]:1":               "fd00:1234::66",
		"[fd00:1234:0:1::66]:1":           "fd00:1234:0:1::/64",
		"[2001:db8:1:2:3:4:5:6]:1":        "2001:db8:1:2::/64", // each network elsewhere
		"[2001:db8:1:2:ffff:ffff::1]:999": "2001:db8:1:2::/64",
		"[fe80::1%eth0]:1":                "fe80::/64",
		"garbage":                         "",
		"":                                "",
	} {
		if got := Source(addr, vpn); got != want {
			t.Errorf("%q: %q want %q", addr, got, want)
		}
	}
	if got := Source("[fd00:1234::10]:1", netip.Prefix{}); got != "fd00:1234::/64" {
		t.Errorf("without a VPN: %q", got)
	}
}
