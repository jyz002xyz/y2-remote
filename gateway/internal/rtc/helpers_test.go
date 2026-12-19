package rtc

import (
	"log/slog"
	"sync"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type nopSink struct{}

func (nopSink) Send(ipc.Message) error { return nil }
func (nopSink) RequestKeyframe()       {}

// recSink records the messages sent to it and the keyframe requests.
type recSink struct {
	mu   sync.Mutex
	msgs []ipc.Message
	kf   int
}

func (r *recSink) Send(m ipc.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
	return nil
}

func (r *recSink) RequestKeyframe() {
	r.mu.Lock()
	r.kf++
	r.mu.Unlock()
}

func (r *recSink) sent() []ipc.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ipc.Message(nil), r.msgs...)
}

func discardLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }
