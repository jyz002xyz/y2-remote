package server

import "testing"

func TestResolveHostLayout(t *testing.T) {
	cases := []struct {
		name     string
		live     Live
		detected string
		want     HostLayoutInfo
	}{
		{"not set, helper finds jp", Live{HostLayout: "us"}, "jp",
			HostLayoutInfo{Layout: "jp", Source: "helper", Detected: "jp"}},
		{"not set, helper finds us", Live{HostLayout: "us"}, "us",
			HostLayoutInfo{Layout: "us", Source: "helper", Detected: "us"}},
		{"not set, no helper", Live{HostLayout: "us"}, "",
			HostLayoutInfo{Layout: "us", Source: "default"}},
		{"not set, unsupported layout", Live{HostLayout: "us"}, "gb",
			HostLayoutInfo{Layout: "us", Source: "default", Detected: "gb", Unsupported: true}},
		{"set and matching", Live{HostLayout: "jp", HostLayoutSet: true}, "jp",
			HostLayoutInfo{Layout: "jp", Source: "config", Detected: "jp"}},
		{"set and different", Live{HostLayout: "us", HostLayoutSet: true}, "jp",
			HostLayoutInfo{Layout: "us", Source: "config", Detected: "jp", Mismatch: true}},
		{"set, helper unknown", Live{HostLayout: "jp", HostLayoutSet: true}, "",
			HostLayoutInfo{Layout: "jp", Source: "config"}},
		{"set, unsupported on the host", Live{HostLayout: "jp", HostLayoutSet: true}, "us+dvorak",
			HostLayoutInfo{Layout: "jp", Source: "config", Detected: "us+dvorak", Unsupported: true}},
	}
	for _, c := range cases {
		got := resolveHostLayout(c.live, c.detected, "")
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}
