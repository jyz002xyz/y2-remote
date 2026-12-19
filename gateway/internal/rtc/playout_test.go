package rtc

import (
	"net"
	"strings"
	"testing"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// The answer agrees to playout-delay only when the client put it in the offer
func TestPlayoutDelayNegotiation(t *testing.T) {
	e, err := NewEngine(net.ParseIP("127.0.0.1"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for _, offerExt := range []bool{true, false} {
		m := &webrtc.MediaEngine{}
		if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: h264Cap(DefaultProfileLevelID), PayloadType: 102}, webrtc.RTPCodecTypeVideo); err != nil {
			t.Fatal(err)
		}
		if offerExt {
			if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
				t.Fatal(err)
			}
		}
		client, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
		offer, err := client.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(offer.SDP, PlayoutDelayURI) != offerExt {
			t.Fatalf("the offer was not built as expected (offerExt=%v)", offerExt)
		}
		p, err := e.NewPeer(nopSink{}, discardLogger(), Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		answer, err := p.HandleOffer(offer.SDP)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(answer, PlayoutDelayURI); got != offerExt {
			t.Errorf("offer has extension=%v but answer has extension=%v", offerExt, got)
		}
		p.Close()
		client.Close()
	}
}

// Attaches playout-delay with min 0 and max 0 to every packet using the negotiated ID; attaches nothing if not negotiated
func TestPlayoutDelayInterceptor(t *testing.T) {
	it, err := playoutDelayFactory{}.NewInterceptor("")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		exts []interceptor.RTPHeaderExtension
		id   uint8
	}{
		{[]interceptor.RTPHeaderExtension{{URI: "urn:ietf:params:rtp-hdrext:sdes:mid", ID: 4}, {URI: PlayoutDelayURI, ID: 6}}, 6},
		{[]interceptor.RTPHeaderExtension{{URI: "urn:ietf:params:rtp-hdrext:sdes:mid", ID: 4}}, 0},
	} {
		var got *rtp.Header
		w := it.BindLocalStream(&interceptor.StreamInfo{RTPHeaderExtensions: c.exts},
			interceptor.RTPWriterFunc(func(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
				got = h
				return 0, nil
			}))
		if _, err := w.Write(&rtp.Header{}, []byte{1}, nil); err != nil {
			t.Fatal(err)
		}
		if c.id == 0 {
			if got.Extension {
				t.Error("attached the extension although it was not negotiated")
			}
			continue
		}
		var pd rtp.PlayoutDelayExtension
		if err := pd.Unmarshal(got.GetExtension(c.id)); err != nil {
			t.Fatalf("cannot read the extension with ID %d: %v", c.id, err)
		}
		if pd.MinDelay != 0 || pd.MaxDelay != 0 {
			t.Errorf("min/max is not 0: %+v", pd)
		}
	}
}
