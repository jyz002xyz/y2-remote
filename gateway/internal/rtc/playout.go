package rtc

import (
	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

// PlayoutDelayURI は RTP のヘッダの拡張 playout-delay（受信側に、再生までの待ちの最小・最大を伝える）。
// 最小・最大を 0 にすると、Chrome は滑らかさのための待ち（ジッタバッファの目標の遅れ・描画の予定）を使わず、
// 復号できたフレームをすぐ表示する（2026-12-15 の計測。docs/ARCHITECTURE.md）。
//
// 送るかどうかはクライアントが決める：クライアントが offer にこの拡張を入れたときだけ answer で合意し、
// 合意したストリームにだけ付ける（クライアントの設定「低遅延の再生」を切ると、offer から外す）。
const PlayoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// playoutDelayFactory は、合意した映像のストリームの各パケットに playout-delay（最小 0・最大 0）を付ける interceptor を作る。
type playoutDelayFactory struct{}

func (playoutDelayFactory) NewInterceptor(string) (interceptor.Interceptor, error) {
	return &playoutDelayInterceptor{}, nil
}

type playoutDelayInterceptor struct {
	interceptor.NoOp
}

// playoutDelayZero は最小 0・最大 0 の値（3 バイト）。
var playoutDelayZero = func() []byte {
	b, err := rtp.PlayoutDelayExtension{MinDelay: 0, MaxDelay: 0}.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}()

// playoutDelayID は、合意した拡張の ID を返す（合意していなければ 0）。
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
		if err := h.SetExtension(uint8(id), playoutDelayZero); err != nil { //nolint:gosec // ID は 1〜255
			return 0, err
		}
		return w.Write(h, payload, a)
	})
}
