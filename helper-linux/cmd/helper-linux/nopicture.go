package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// noPictureEvery is how often a screen sharing session without a first video frame checks whether the display is off.
// The client says that there is no picture after 3 seconds.
const noPictureEvery = 2 * time.Second

// sendNoPicture tells the gateway why there is no picture (CONTROL no_picture), if it understands that message.
func (h *helper) sendNoPicture(c *ipc.Conn, reason string) {
	if !c.Remote().Has(ipc.CapNoPicture) {
		return
	}
	if err := c.Send(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: reason}); err != nil {
		h.log.Debug("cannot send no_picture", "err", err)
	}
}

// displayIsOff reports whether the display is known to be off.
func (h *helper) displayIsOff(ctx context.Context) bool {
	read := h.displayOff
	if read == nil {
		read = mutter.DisplayOff
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	off, err := read(ctx)
	if err != nil {
		h.log.Debug("cannot read whether the display is on", "err", err)
	}
	return err == nil && off
}

// sendStartFailed sends no_picture after the session could not be started.
func (h *helper) sendStartFailed(ctx context.Context, c *ipc.Conn) {
	if !c.Remote().Has(ipc.CapNoPicture) {
		return
	}
	reason := ipc.NoPictureFailed
	if h.displayIsOff(ctx) {
		reason = ipc.NoPictureDisplayOff
	}
	h.sendNoPicture(c, reason)
}

// watchFirstFrame tells the gateway when no video frame has come because the display is off: Mutter then draws nothing.
// It ends with the first frame, or once it has been told. With the display on nothing is said: why no frame comes is not
// known. A virtual monitor has no display that could be off.
func (h *helper) watchFirstFrame(ctx context.Context, c *ipc.Conn, st backend.Stream, seen *atomic.Bool) {
	if st.Virtual || !c.Remote().Has(ipc.CapNoPicture) {
		return
	}
	every := h.noPictureEvery
	if every == 0 {
		every = noPictureEvery
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if seen.Load() {
			return
		}
		if h.displayIsOff(ctx) && !seen.Load() && ctx.Err() == nil {
			h.log.Info("no picture: the display is off")
			h.sendNoPicture(c, ipc.NoPictureDisplayOff)
			return
		}
	}
}
