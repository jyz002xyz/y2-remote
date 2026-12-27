package helper

import (
	"sync"
	"time"
)

// gateSettle is how long the pictures are dropped after the secure desktop came to the front: what y2-wincap captured
// before that shows the user's desktop, and may still be on its way.
const gateSettle = 200 * time.Millisecond

type gateState int

const (
	gateClosed   gateState = iota // the secure desktop is not the input desktop: nothing passes
	gateSettling                  // it is since a moment ago
	gateWaiting                   // a new picture was asked for; the video starts with its keyframe
	gateOpen
)

// secureGate lets the pictures and the cursor of the secure helper out only while the secure desktop is the input desktop.
//
// The secure helper follows the input desktop, and it also captures while an elevated window is in front of the user's
// desktop, for the monitor's size only (D25). There is no sign on the screen for what it captures, so the helper decides
// here, and not the gateway, that nothing of the user's desktop is sent.
type secureGate struct {
	secure func() bool // the secure desktop is the input desktop right now
	settle time.Duration
	fresh  func() // asks y2-wincap for a new picture of the whole screen, a keyframe and the cursor

	mu    sync.Mutex
	state gateState
	turn  int // changes with every opening
}

// newSecureGate is called before the capture starts: if the secure desktop is in front already, there is no earlier
// picture to keep back.
func newSecureGate(secure func() bool, settle time.Duration, fresh func()) *secureGate {
	g := &secureGate{secure: secure, settle: settle, fresh: fresh}
	if secure() {
		g.state = gateOpen
	}
	return g
}

// look brings the state in step with the desktop (with mu held).
func (g *secureGate) look() {
	switch {
	case !g.secure():
		g.state = gateClosed
	case g.state == gateClosed:
		g.state = gateSettling
		g.turn++
		turn := g.turn
		time.AfterFunc(g.settle, func() {
			g.mu.Lock()
			ok := g.state == gateSettling && g.turn == turn
			if ok {
				g.state = gateWaiting
			}
			g.mu.Unlock()
			if ok {
				g.fresh()
			}
		})
	}
}

// video reports whether a frame may be sent.
func (g *secureGate) video(keyframe bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.look()
	if g.state == gateWaiting && keyframe {
		g.state = gateOpen
	}
	return g.state == gateOpen
}

// cursor reports whether cursor shapes and positions may be sent.
func (g *secureGate) cursor() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.look()
	return g.state >= gateWaiting
}
