package lannet

import (
	"net/netip"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

const testUUID = "0a1b2c3d-1111-2222-3333-444455556666"

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.0/24 nm:" + testUUID:                                        "",
		"192.168.1.0/24   nm:0A1B2C3D-1111-2222-3333-444455556666":             "192.168.1.0/24 nm:" + testUUID,
		"192.168.1.0/24 router:02-00-5E-10-00-01 nm:" + testUUID:               "192.168.1.0/24 nm:" + testUUID + " router:02:00:5e:10:00:01",
		"fd00:1:2:3::/64 if:enp1s0 router:02:00:5e:10:00:01":                   "",
		"0.0.0.0/0 nm:" + testUUID:                                             "error",
		"8.8.8.0/24 nm:" + testUUID:                                            "error",
		"10.0.0.0/8 nm:" + testUUID:                                            "error",
		"192.168.1.5/24 nm:" + testUUID:                                        "error",
		"192.168.1.0/24":                                                       "error",
		"nm:" + testUUID:                                                       "error",
		"192.168.1.0/24 nm:":                                                   "error",
		"192.168.1.0/24 nm:Home":                                               "error",
		"192.168.1.0/24 ssid:Home":                                             "error",
		"192.168.1.0/24 router:02:00:5e:10:00:01":                              "error",
		"192.168.1.0/24 if:eth0":                                               "error",
		"192.168.1.0/24 if:eth0 router:":                                       "error",
		"192.168.1.0/24 if:eth0 router:00:00:00:00:00:00":                      "error",
		"192.168.1.0/24 if:eth0 router:ff:ff:ff:ff:ff:ff":                      "error",
		"192.168.1.0/24 if:eth0 router:02:00:5e:10:00:01 nm:" + testUUID:       "error",
		"192.168.1.0/24 nm:" + testUUID + " nm:" + testUUID:                    "error",
		"192.168.1.0/24 if:../x router:02:00:5e:10:00:01":                      "error",
		"192.168.1.0/24 192.168.2.0/24 nm:" + testUUID:                         "error",
		"192.168.1.0/24 if:eth0 router:02:00:5e:10:00:01:02:03":                "error",
		"192.168.1.0/24 if:eth0 router:02:00:5e:10:00:01 router:192.168.1.1/3": "error",
	} {
		n, err := Parse(in)
		switch {
		case want == "error":
			if err == nil {
				t.Errorf("%q accepted: %s", in, n)
			}
		case err != nil:
			t.Errorf("%q: %v", in, err)
		default:
			if want == "" {
				want = in
			}
			if n.String() != want {
				t.Errorf("%q: %s", in, n)
			}
		}
	}
}

func TestPickAddr(t *testing.T) {
	p := netip.MustParsePrefix("192.168.1.0/24")
	a := func(s ...string) (out []netip.Addr) {
		for _, x := range s {
			out = append(out, netip.MustParseAddr(x))
		}
		return
	}
	if g, err := pickAddr(p, a("10.0.0.1", "192.168.1.7", "::ffff:192.168.1.7", "fe80::1")); err != nil || g.String() != "192.168.1.7" {
		t.Error(g, err)
	}
	if _, err := pickAddr(p, a("192.168.1.7", "192.168.1.8")); err != vpnnet.ReasonAmbiguous {
		t.Error(err)
	}
	if _, err := pickAddr(p, a("192.168.2.7")); err != vpnnet.ReasonNoAddress {
		t.Error(err)
	}
}

func TestFreshRouter(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		confirmed, updated time.Duration
		woke               time.Time
		want               bool
	}{
		{0, 0, time.Time{}, true},
		{50 * time.Second, time.Hour, time.Time{}, true},
		{60 * time.Second, 0, time.Time{}, false}, // the kernel starts new entries at twice 30 seconds
		{5 * time.Second, 0, now.Add(-3 * time.Second), false},
		{2 * time.Second, 0, now.Add(-3 * time.Second), true},
		{2 * time.Second, 2 * time.Second, now.Add(-3 * time.Second), true},
		{0, 5 * time.Second, now.Add(-3 * time.Second), false},
		{0, 0, now, false},
	} {
		if got := freshRouter(c.confirmed, c.updated, now, c.woke); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}
