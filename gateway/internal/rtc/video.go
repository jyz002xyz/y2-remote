package rtc

import (
	"sync"
	"sync/atomic"

	"github.com/pion/webrtc/v4/pkg/media"
)

// VideoQueueLen is the capacity of each peer's video send queue (in frames; about 0.25 s at 30 fps).
const VideoQueueLen = 8

// sampleWriter is where video samples are written (webrtc.TrackLocalStaticSample; replaced in tests).
type sampleWriter interface {
	WriteSample(media.Sample) error
}

// videoQueue is a bounded per-peer video send queue.
// On overflow it drops that frame and every following frame until the next keyframe (P-frames whose
// reference is missing cannot be decoded anyway). It requests a keyframe at the moment it overflows.
type videoQueue struct {
	w          sampleWriter
	requestKey func()

	mu       sync.Mutex
	q        chan media.Sample
	closed   bool
	waitKey  bool // drop until the next keyframe
	overflow bool // whether waitKey is due to overflow (the wait right after connecting is not counted as dropped)

	dropped atomic.Uint64
	done    chan struct{}
}

func newVideoQueue(w sampleWriter, requestKey func()) *videoQueue {
	v := &videoQueue{
		w:          w,
		requestKey: requestKey,
		q:          make(chan media.Sample, VideoQueueLen),
		waitKey:    true, // a new peer can only start decoding from a keyframe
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

// enqueue puts one frame in the queue. It never blocks.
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

// Dropped returns the number of frames dropped due to backpressure.
func (v *videoQueue) Dropped() uint64 { return v.dropped.Load() }

func (v *videoQueue) close() {
	v.mu.Lock()
	if !v.closed {
		v.closed = true
		close(v.q)
	}
	v.mu.Unlock()
}
