package rtc

import (
	"sync"
	"sync/atomic"

	"github.com/pion/webrtc/v4/pkg/media"
)

// VideoQueueLen はピアごとの映像送信キューの上限（フレーム数、30fps で約 0.25 秒分）。
const VideoQueueLen = 8

// sampleWriter は映像サンプルの書き込み先（webrtc.TrackLocalStaticSample。テストでは差し替える）。
type sampleWriter interface {
	WriteSample(media.Sample) error
}

// videoQueue はピアごとの上限付き映像送信キュー。
// あふれたらそのフレームを捨て、次のキーフレームまで以降のフレームも捨てる（参照先が欠けた P フレームを
// 送っても復号できないため）。あふれた時点でキーフレームを要求する。
type videoQueue struct {
	w          sampleWriter
	requestKey func()

	mu       sync.Mutex
	q        chan media.Sample
	closed   bool
	waitKey  bool // 次のキーフレームまで捨てる
	overflow bool // waitKey があふれによるものか（接続直後の待機は破棄数に数えない）

	dropped atomic.Uint64
	done    chan struct{}
}

func newVideoQueue(w sampleWriter, requestKey func()) *videoQueue {
	v := &videoQueue{
		w:          w,
		requestKey: requestKey,
		q:          make(chan media.Sample, VideoQueueLen),
		waitKey:    true, // 新しいピアはキーフレームからしか復号できない
		done:       make(chan struct{}),
	}
	go v.run()
	return v
}

func (v *videoQueue) run() {
	defer close(v.done)
	for s := range v.q {
		_ = v.w.WriteSample(s)
	}
}

// enqueue は 1 フレームをキューに入れる。決してブロックしない。
func (v *videoQueue) enqueue(s media.Sample, keyframe bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return
	}
	if v.waitKey {
		if !keyframe {
			if v.overflow {
				v.dropped.Add(1)
			}
			return
		}
		v.waitKey, v.overflow = false, false
	}
	select {
	case v.q <- s:
	default:
		v.dropped.Add(1)
		v.waitKey, v.overflow = true, true
		go v.requestKey()
	}
}

// Dropped は背圧で捨てたフレーム数を返す。
func (v *videoQueue) Dropped() uint64 { return v.dropped.Load() }

func (v *videoQueue) close() {
	v.mu.Lock()
	if !v.closed {
		v.closed = true
		close(v.q)
	}
	v.mu.Unlock()
}
