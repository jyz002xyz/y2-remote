package rtc

import (
	"net"
	"strings"
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestProfileLevelID(t *testing.T) {
	aud := []byte{0, 0, 0, 1, 0x09, 0xf0}
	cases := []struct {
		name string
		au   []byte
		want string
		ok   bool
	}{
		{"VA-API (42c028 -> 42e028)", append(append([]byte{}, aud...), 0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x28, 0x8d, 0, 0, 1, 0x68, 0xce), "42e028", true},
		{"x264 (42c01f, 3-byte start code)", []byte{0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0xda, 0, 0, 1, 0x65, 0x88}, "42e01f", true},
		{"Baseline (no constraint_set1) is kept as is", []byte{0, 0, 0, 1, 0x67, 0x42, 0x00, 0x1e, 0x01}, "42001e", true},
		{"High", []byte{0, 0, 0, 1, 0x67, 0x64, 0x00, 0x33, 0xac}, "640033", true},
		{"emulation prevention", []byte{0, 0, 0, 1, 0x67, 0x42, 0x00, 0x00, 0x03, 0x01, 0xff}, "420000", true},
		{"no SPS", []byte{0, 0, 0, 1, 0x41, 0x9a, 0x00}, "", false},
		{"SPS too short", []byte{0, 0, 0, 1, 0x67, 0x42}, "", false},
		{"empty", nil, "", false},
	}
	for _, c := range cases {
		got, ok := ProfileLevelID(c.au)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %q,%v want %q,%v", c.name, got, ok, c.want, c.ok)
		}
	}
}

func TestLevelName(t *testing.T) {
	for in, want := range map[string]string{"42e01f": "3.1", "42e028": "4.0", "42e033": "5.1", "42e009": "1b", "zz": "?"} {
		if got := LevelName(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

// For a browser offer (offering 42e01f and 42001f, as Safari does), the answer uses the level derived from the SPS (4.0)
func TestAnswerUsesStreamLevel(t *testing.T) {
	e, err := NewEngine(net.ParseIP("127.0.0.1"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	m := &webrtc.MediaEngine{}
	for i, plid := range []string{"42e01f", "42001f"} {
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=" + plid,
		}, PayloadType: webrtc.PayloadType(100 + i)}, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
	}
	client, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	p, err := e.NewPeerH264("42e028", nopSink{}, discardLogger(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	answer, err := p.HandleOffer(offer.SDP)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(answer, "profile-level-id=42e028") || strings.Contains(answer, "profile-level-id=42e01f") {
		t.Fatalf("the answer's profile-level-id is not the one from the SPS:\n%s", answer)
	}
	if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatalf("the client does not accept the answer: %v", err)
	}
}

func TestSetAnswerLevel(t *testing.T) {
	sdp := "v=0\r\na=fmtp:100 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f\r\na=fmtp:101 profile-level-id=42001f;packetization-mode=1\r\na=fmtp:97 apt=100\r\n"
	got := SetAnswerLevel(sdp, "42e028")
	want := "v=0\r\na=fmtp:100 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e028\r\na=fmtp:101 profile-level-id=42001f;packetization-mode=1\r\na=fmtp:97 apt=100\r\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
	if SetAnswerLevel(sdp, "") != sdp {
		t.Fatal("an empty plid should leave the SDP unchanged")
	}
}
