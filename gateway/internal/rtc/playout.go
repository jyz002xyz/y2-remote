package rtc

import (
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// PlayoutDelayURI is the RTP header extension playout-delay (tells the receiver the minimum and maximum delay
// before playout). With minimum and maximum set to 0, Chrome skips the delay it adds for smoothness (the jitter
// buffer's target delay and the render schedule) and shows each frame as soon as it is decoded (measured
// 2026-12-15; docs/ARCHITECTURE.md).
//
// The client decides whether it is sent: the answer agrees to it only when the client put this extension in its
// offer, and it is attached only to the negotiated stream (turning off the client setting "low-latency playout"
// removes it from the offer).
const PlayoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// playoutDelayFactory creates an interceptor that attaches playout-delay (min 0, max 0) to every packet of the
// negotiated video stream.
type playoutDelayFactory struct{}

func (playoutDelayFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &playoutDelayInterceptor{}, nil
}

type playoutDelayInterceptor struct {
	interceptor.NoOp
}

// playoutDelayZero is the value for min 0, max 0 (3 bytes).
var playoutDelayZero = func() []byte {
	b, err := rtp.PlayoutDelayExtension{MinDelay: 0, MaxDelay: 0}.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}()

// playoutDelayID returns the ID of the negotiated extension (0 if it was not negotiated).
func playoutDelayID(info *interceptor.StreamInfo) int {
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == PlayoutDelayURI {
			return e.ID
		}
	}
	return 0
}

func (*playoutDelayInterceptor) BindLocalStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	id := playoutDelayID(info)
	if id == 0 {
		return w
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, payload []byte, a interceptor.Attributes) (int, error) {
		if err := h.SetExtension(uint8(id), playoutDelayZero); err != nil { //nolint:gosec // ID is 1-255
			return 0, err
		}
		return w.Write(h, payload, a)
	})
}
