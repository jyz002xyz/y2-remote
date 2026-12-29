package main

import (
	"context"
	"fmt"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// The size of the virtual monitor of a headless session can follow the client's screen (CONTROL set_screen, capability
// fit_screen). Unless the client asks for a size, the monitor is made as before, with the one mode of -virtual-size.
// A real monitor is never touched.

// fitter is an Opener that can make a virtual monitor of a chosen size (mutter.Opener).
type fitter interface {
	CanFit(ctx context.Context) bool
	Fit(w, h int)
}

// canFit reports whether to declare fit_screen. Only y2-capture can ask Mutter for a size.
func (h *helper) canFit(ctx context.Context) bool {
	f, ok := h.opener.(fitter)
	if !ok || h.enc.Capture == "" || h.captureBroken.Load() || h.noFit.Load() {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return f.CanFit(ctx)
}

// setScreen handles set_screen: the size is for the next screen sharing session and, if the one that runs was made with
// a chosen size, for that one too (the gateway restarts sharing to change between a chosen and the usual size).
func (h *helper) setScreen(cp *capture, w, height int) {
	f, ok := h.opener.(fitter)
	if !ok {
		return
	}
	h.log.Debug("size of the screen asked for", "size", fmt.Sprintf("%dx%d", w, height))
	f.Fit(w, height)
	if cp != nil && w > 0 && cp.sess.Stream().Resizable {
		h.enc.Resize(w, height)
	}
}

// noteSize tells the session the size that the monitor has now: a picture of that size has come.
func noteSize(sess backend.Session, i video.Info) {
	if r, ok := sess.(backend.Resizer); ok && sess.Stream().Resizable {
		r.SetSize(i.ScreenWidth, i.ScreenHeight)
	}
}

// isSetScreen returns the message if it is set_screen.
func isSetScreen(m ipc.Message) (*ipc.Control, bool) {
	c, ok := m.(*ipc.Control)
	return c, ok && c.Kind == ipc.CtrlSetScreen
}
