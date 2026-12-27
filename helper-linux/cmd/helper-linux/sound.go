package main

import (
	"context"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// soundRun is one recording of the host's sound. It never outlives the screen sharing period.
type soundRun struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when nothing is recorded any more
}

func (r *soundRun) running() bool {
	if r == nil {
		return false
	}
	select {
	case <-r.done:
		return false
	default:
		return true
	}
}

// end ends the recording without waiting for its end.
func (r *soundRun) end() {
	if r != nil {
		r.cancel()
	}
}

// stop ends the recording and waits for its end.
func (r *soundRun) stop() {
	if r != nil {
		r.end()
		<-r.done
	}
}

// soundUsable reports whether this helper can send the host's sound: not with sound = false in its own settings,
// whatever the gateway asks for.
func soundUsable(allowed bool, capture string) bool { return allowed && video.CanSound(capture) }

// setSound starts or stops sending the host's sound (CONTROL set_sound). cp is nil while the screen is not shared:
// nothing is recorded then. "On" is reported when the first packet was sent, "off" when nothing is recorded any more.
func (h *helper) setSound(ctx context.Context, l *link, cp *capture, on bool) {
	if cp == nil || !on {
		if cp != nil {
			cp.sound.stop()
			cp.sound = nil
		}
		h.sendSoundState(l, false)
		return
	}
	if cp.sound.running() {
		h.sendSoundState(l, true)
		return
	}
	sctx, cancel := context.WithCancel(ctx)
	r := &soundRun{cancel: cancel, done: make(chan struct{})}
	cp.sound = r
	h.log.Info("sending the host's sound, as a device asked for it")
	run := h.runSound
	if run == nil {
		run = func(ctx context.Context, out func(uint64, []byte) error) error {
			return video.RunSound(ctx, h.enc.Capture, out)
		}
	}
	go func() {
		defer cancel()
		first := true
		err := run(sctx, func(pts uint64, p []byte) error {
			if err := l.send(&ipc.AudioFrame{PTSMicros: pts, Data: p}); err != nil {
				return err
			}
			if first {
				first = false
				h.sendSoundState(l, true)
			}
			return nil
		})
		close(r.done)
		if sctx.Err() != nil {
			h.log.Info("stopped sending the host's sound")
			return // stopped by request, which reports it, or with the screen sharing
		}
		h.log.Warn("cannot send the host's sound", "err", err)
		h.sendSoundState(l, false)
	}()
}

func (h *helper) sendSoundState(l *link, on bool) {
	if err := l.send(&ipc.Control{Kind: ipc.CtrlSoundState, Active: &on}); err != nil {
		h.log.Debug("cannot send sound_state", "err", err)
	}
}
