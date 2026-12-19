package rtc

import (
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// answerCandidates はブラウザ相当の offer に対してゲートウェイが返す answer の候補行を集める。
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
		t.Fatal("候補の収集が終わりません")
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
		t.Fatal("候補がありません")
	}
	for _, c := range cands {
		t.Log(c)
		if f := strings.Fields(c); len(f) < 8 || f[4] != ip || f[7] != "host" || strings.HasSuffix(f[4], ".local") {
			t.Errorf("%s 以外の候補が含まれています: %s", ip, c)
		}
	}
}

// -ice-ip 未指定時は -listen のアドレス（ここでは 127.0.0.1）の候補だけを出し、mDNS 候補は出さない
func TestCandidatesLoopbackOnly(t *testing.T) {
	checkOnly(t, answerCandidates(t, net.ParseIP("127.0.0.1")), "127.0.0.1")
}

func TestNewEngineRequiresIP(t *testing.T) {
	if _, err := NewEngine(nil, 0); err == nil {
		t.Fatal("IP なしは拒否するはず")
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

// Y2_TEST_ICE_IP にこのマシンの Tailscale アドレスを入れると、その IP の候補だけが出ることを確認する。
func TestCandidatesICEIP(t *testing.T) {
	s := os.Getenv("Y2_TEST_ICE_IP")
	if s == "" {
		t.Skip("Y2_TEST_ICE_IP が未設定")
	}
	checkOnly(t, answerCandidates(t, net.ParseIP(s)), s)
}
