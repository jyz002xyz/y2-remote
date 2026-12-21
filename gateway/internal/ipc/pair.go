package ipc

import (
	"context"
	"log/slog"
	"sync"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// switchDrop is how long key presses and committed text are dropped after a Pair switches between its helpers
// (decision D23): text meant for the lock screen must not reach the user's applications when the desktop switches back
// (or the other way round). A variable for tests.
var switchDrop = time.Second

type side int

const (
	sideUser side = iota
	sideSecure
)

// Pair is the helper connection of the Windows gateway service (docs/SECURE-INPUT.md, decisions D22 and D23): the user
// helper and the secure desktop helper of the console session. To the server it looks like one Link. Video, input,
// cursor and scenes go to and come from the secure helper while it reports (CONTROL desktop) that its desktop (the lock
// screen or a UAC prompt) is the input desktop, and from the user helper otherwise. The clipboard is the user helper's
// only. Switching is not logged: it would tell when the host was locked.
type Pair struct {
	links [2]*Link
	h     Handlers
	now   func() time.Time

	// switchMu orders switches with SetCapture (both talk to the links; taken before mu)
	switchMu sync.Mutex

	mu         sync.Mutex
	active     side
	secureDesk bool      // the secure helper reports its desktop is the input desktop
	want       bool      // capture wanted (whether there are clients)
	dropUntil  time.Time // key presses and text are dropped until then (after a switch)
	scene      [2]string // the last input_scene from each helper
}

// NewPair creates a Pair of the user helper at user and the secure desktop helper at secure. Run starts connecting.
func NewPair(user, secure string, h Handlers, log *slog.Logger) *Pair {
	p := &Pair{h: h, now: time.Now}
	p.links[sideUser] = NewLink(user, p.handlers(sideUser), log)
	p.links[sideSecure] = NewLink(secure, p.handlers(sideSecure), log.With("helper", "secure"))
	return p
}

// handlers passes on what arrives from the helper on side s while it is the active one; the secure helper's CONTROL
// desktop decides which one is.
func (p *Pair) handlers(s side) Handlers {
	return Handlers{
		OnVideo: func(f *proto.VideoFrame) {
			if p.isActive(s) && p.h.OnVideo != nil {
				p.h.OnVideo(f)
			}
		},
		OnControl: func(c *proto.Control) {
			switch {
			case c.Kind == proto.CtrlDesktop:
				if s == sideSecure {
					p.mu.Lock()
					p.secureDesk = *c.Active
					p.mu.Unlock()
					p.update()
				}
				return
			case c.Kind == proto.CtrlInputScene:
				p.mu.Lock()
				p.scene[s] = c.Scene
				p.mu.Unlock()
			}
			if p.isActive(s) && p.h.OnControl != nil {
				p.h.OnControl(c)
			}
		},
		OnCursorShape: func(c *proto.CursorShape) {
			if p.isActive(s) && p.h.OnCursorShape != nil {
				p.h.OnCursorShape(c)
			}
		},
		OnCursorState: func(c *proto.CursorState) {
			if p.isActive(s) && p.h.OnCursorState != nil {
				p.h.OnCursorState(c)
			}
		},
		OnClipControl: func(c *proto.ClipControl) {
			if s == sideUser && p.h.OnClipControl != nil {
				p.h.OnClipControl(c)
			}
		},
		OnClipData: func(d *proto.ClipData) {
			if s == sideUser && p.h.OnClipData != nil {
				p.h.OnClipData(d)
			}
		},
		OnStatus: func(st Status) {
			if s == sideSecure && !st.Connected {
				p.mu.Lock()
				p.secureDesk = false
				p.scene[sideSecure] = ""
				p.mu.Unlock()
			}
			if s == sideUser && !st.Connected {
				p.mu.Lock()
				p.scene[sideUser] = ""
				p.mu.Unlock()
			}
			if !p.update() && p.isActive(s) && p.h.OnStatus != nil {
				p.h.OnStatus(p.Status())
			}
		},
		OnCaptureStart: func() {
			if p.isActive(s) && p.h.OnCaptureStart != nil {
				p.h.OnCaptureStart()
			}
		},
	}
}

func (p *Pair) isActive(s side) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active == s
}

func (p *Pair) activeLink() *Link {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.links[p.active]
}

// update switches to the helper that should be active now and reports whether it switched. Switching releases what
// is held on the old helper, moves screen capture, starts the drop of key presses and text (switchDrop), tells the
// server the new status and scene, and asks for a keyframe.
func (p *Pair) update() bool {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	p.mu.Lock()
	next := sideUser
	if p.secureDesk && p.links[sideSecure].Status().Connected {
		next = sideSecure
	}
	if next == p.active {
		p.mu.Unlock()
		return false
	}
	old := p.links[p.active]
	p.active = next
	p.dropUntil = p.now().Add(switchDrop)
	want := p.want
	scene := p.scene[next]
	p.mu.Unlock()
	if next == sideSecure && scene == "" {
		scene = proto.SceneLocked // the secure helper tells its scene only when it injects
	}

	_ = old.Send(&proto.Control{Kind: proto.CtrlReleaseAll})
	old.setCapture(false, true)
	if p.h.OnStatus != nil {
		p.h.OnStatus(p.Status())
	}
	if scene != "" && p.h.OnControl != nil {
		p.h.OnControl(&proto.Control{Kind: proto.CtrlInputScene, Scene: scene})
	}
	nl := p.links[next]
	nl.setCapture(want, true)
	nl.RequestKeyframe()
	return true
}

// dropping reports whether m is a key press or committed text within switchDrop of a switch.
func (p *Pair) dropping(m proto.Message) bool {
	switch v := m.(type) {
	case *proto.Text:
	case *proto.Key:
		if !v.Down {
			return false
		}
	default:
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.now().Before(p.dropUntil)
}

// Send sends a message to the active helper. Clipboard messages go to the user helper; the host layout goes to both.
// Key presses and committed text within switchDrop of a switch are dropped (nil error: the drop is not logged).
func (p *Pair) Send(m proto.Message) error {
	switch v := m.(type) {
	case *proto.ClipControl, *proto.ClipData:
		return p.links[sideUser].Send(m)
	case *proto.Control:
		if v.Kind == proto.CtrlHostLayout {
			act := p.activeLink()
			for _, l := range p.links {
				if l != act {
					_ = l.Send(m)
				}
			}
			return act.Send(m)
		}
	}
	if p.dropping(m) {
		return nil
	}
	return p.activeLink().Send(m)
}

// SendKey sends a KEY to the active helper (see Link.SendKey), dropping a key press within switchDrop of a switch.
func (p *Pair) SendKey(k *proto.Key, source string) error {
	if p.dropping(k) {
		return nil
	}
	return p.activeLink().SendKey(k, source)
}

// RequestKeyframe asks the active helper for a keyframe.
func (p *Pair) RequestKeyframe() { p.activeLink().RequestKeyframe() }

// SetCapture sets whether screen capture is wanted; only the active helper captures.
func (p *Pair) SetCapture(want bool) {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	p.mu.Lock()
	p.want = want
	l := p.links[p.active]
	p.mu.Unlock()
	l.SetCapture(want)
}

// CaptureClosed records that the active helper's capture was closed from outside (Link.CaptureClosed).
func (p *Pair) CaptureClosed() { p.activeLink().CaptureClosed() }

// BeginShutdown tells both links that the gateway is shutting down.
func (p *Pair) BeginShutdown() {
	for _, l := range p.links {
		l.BeginShutdown()
	}
}

// Status is the active helper's status. The host layout comes from the user helper while it is connected, so that a
// switch does not change it (nor log it).
func (p *Pair) Status() Status {
	p.mu.Lock()
	act := p.active
	p.mu.Unlock()
	st := p.links[act].Status()
	if act == sideSecure {
		if u := p.links[sideUser].Status(); u.Connected {
			st.Hello.HostLayout, st.Hello.HostLayoutFrom = u.Hello.HostLayout, u.Hello.HostLayoutFrom
		}
	}
	return st
}

// Run connects to both helpers until ctx is done.
func (p *Pair) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for _, l := range p.links {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l.Run(ctx)
		}()
	}
	wg.Wait()
}
