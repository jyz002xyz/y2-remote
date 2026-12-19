package rtc

import (
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// answerCandidates collects the candidate lines of the answer the gateway returns for a browser-like offer.
func answerCandidates(t *testing.T, iceIP net.IP) []string {
	t.Helper()
	e, err := NewEngine(iceIP, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	client, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateDataChannel("control", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}

	p, err := e.NewPeer(nopSink{}, discardLogger(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	done := webrtc.GatheringCompletePromise(p.pc)
	if _, err := p.HandleOffer(offer.SDP); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("candidate gathering did not complete")
	}
	var out []string
	for _, l := range strings.Split(p.pc.LocalDescription().SDP, "\r\n") {
		if strings.HasPrefix(l, "a=candidate:") {
			out = append(out, l)
		}
	}
	return out
}

func checkOnly(t *testing.T, cands []string, ip string) {
	t.Helper()
	if len(cands) == 0 {
		t.Fatal("no candidates")
	}
	for _, c := range cands {
		t.Log(c)
		if f := strings.Fields(c); len(f) < 8 || f[4] != ip || f[7] != "host" || strings.HasSuffix(f[4], ".local") {
			t.Errorf("contains a candidate other than %s: %s", ip, c)
		}
	}
}

// Without -ice-ip, only candidates for the -listen address (here 127.0.0.1) are emitted, and no mDNS candidates
func TestCandidatesLoopbackOnly(t *testing.T) {
	checkOnly(t, answerCandidates(t, net.ParseIP("127.0.0.1")), "127.0.0.1")
}

func TestNewEngineRequiresIP(t *testing.T) {
	if _, err := NewEngine(nil, 0); err == nil {
		t.Fatal("a missing IP should be rejected")
	}
}

func TestEngineAddr(t *testing.T) {
	e, err := NewEngine(net.ParseIP("127.0.0.1"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.Addr() != "127.0.0.1:0" {
		t.Fatalf("Addr = %s", e.Addr())
	}
}

// With this machine's Tailscale address in Y2_TEST_ICE_IP, checks that only candidates for that IP are emitted.
func TestCandidatesICEIP(t *testing.T) {
	s := os.Getenv("Y2_TEST_ICE_IP")
	if s == "" {
		t.Skip("Y2_TEST_ICE_IP is not set")
	}
	checkOnly(t, answerCandidates(t, net.ParseIP(s)), s)
}
