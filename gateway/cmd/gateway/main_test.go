package main

import (
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
)

func TestTLSFiles(t *testing.T) {
	const c, k = tlscert.DefaultCert, tlscert.DefaultKey
	cases := []struct {
		name     string
		listen   string
		cert     string
		explicit bool
		want     string
	}{
		{"直接 TLS（Tailscale のアドレス）は既定の証明書", "100.100.10.20:8443", c, false, c},
		{"直接 TLS で証明書を指定", "100.100.10.20:8443", "/tmp/x.pem", true, "/tmp/x.pem"},
		{"ローカル・serve 構成は平文", "127.0.0.1:8443", c, false, ""},
		{"ループバックでも明示すれば TLS", "127.0.0.1:18453", "/tmp/x.pem", true, "/tmp/x.pem"},
		{"不正な待ち受けは平文のまま（起動時の検査で拒否される）", "0.0.0.0:8443", c, false, ""},
	}
	for _, tc := range cases {
		key := k
		if tc.explicit {
			key = "/tmp/k.pem"
		}
		gotC, gotK := tlsFiles(tc.listen, tc.cert, key, tc.explicit)
		if gotC != tc.want || (tc.want == "") != (gotK == "") {
			t.Errorf("%s: %q %q", tc.name, gotC, gotK)
		}
	}
}

func TestResolveTailscale(t *testing.T) {
	old := tailscaleCmd
	defer func() { tailscaleCmd = old }()
	tailscaleCmd = []string{"printf", "100.64.1.2\n100.64.9.9\n"}
	cases := []struct {
		in       string
		withPort bool
		want     string
	}{
		{"tailscale:8443", true, "100.64.1.2:8443"},
		{"tailscale", false, "100.64.1.2"},
		{"127.0.0.1:8443", true, "127.0.0.1:8443"},
		{"", false, ""},
		{"100.64.0.5", false, "100.64.0.5"},
	}
	for _, c := range cases {
		got, err := resolveTailscale(c.in, c.withPort)
		if err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	tailscaleCmd = []string{"false"}
	if _, err := resolveTailscale("tailscale:8443", true); err == nil {
		t.Error("tailscale が失敗しても成功した")
	}
	tailscaleCmd = []string{"true"}
	if _, err := resolveTailscale("tailscale", false); err == nil {
		t.Error("アドレスがなくても成功した")
	}
}
