package ipc

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// switchDrop is how long key presses and committed text are dropped after a Pair switches between the desktops
// (decision D23): text meant for the lock screen must not reach the user's applications when the desktop switches back
// (or the other way round). A variable for tests.
var switchDrop = time.Second

type side int

const (
	sideUser side = iota
	sideSecure
)

// Pair is the helper connection of the Windows gateway service (docs/SECURE-INPUT.md, decisions D22, D23 and D25):
// the user helper and the secure desktop helper of the console session. To the server it looks like one Link.
//
//   - Video, cursor, scenes and status come from the secure helper while it reports (CONTROL desktop) that its desktop
//     (the lock screen or a UAC prompt) is the input desktop, and from the user helper otherwise (the video side)
//   - Input goes to the video side, except while the secure helper reports (CONTROL elevated_front) that an elevated
//     program's window is in front of the normal desktop: the user helper's input is dropped by UIPI then, so input
//     goes to the secure helper, which is not subject to it (the input side, D25). The secure helper captures too
//     meanwhile (its injection needs the monitor y2-wincap reports); its video is not passed on
//   - The clipboard is the user helper's only. The host layout goes to both
//
// Switching is not logged: it would tell when the host was locked, or when an elevated program was in front.
type Pair struct {
	links [2]*Link
	h     Handlers
	now   func() time.Time

	// switchMu orders switches with SetCapture (both talk to the links; taken before mu)
	switchMu sync.Mutex

	mu          sync.Mutex
	active      side            // the video side
	input       side            // the input side
	secureDesk  bool            // the secure helper reports its desktop is the input desktop
	elevated    bool            // the secure helper reports an elevated window in front of the normal desktop
	want        bool            // capture wanted (whether there are clients)
	dropUntil   time.Time       // key presses and text are dropped until then (after a desktop switch)
	scene       [2]string       // the last input_scene from each helper
	userBlocked bool            // the last input_blocked from the user helper
	sentBlocked bool            // the input_blocked state last passed to the server
	held        map[string]bool // keys pressed through the user helper and not released (W3C codes)
	closing     bool            // capture_closed from the helper on side closer is being passed to the server
	closer      side

	counts pairCounts
}

// NewPair creates a Pair of the user helper at user and the secure desktop helper at secure. Run starts connecting.
func NewPair(user, secure string, h Handlers, log *slog.Logger) *Pair {
	p := &Pair{h: h, now: time.Now, held: map[string]bool{}}
	p.counts.reply = func(c proto.InputCounts) {
		if h.OnControl != nil {
			h.OnControl(&proto.Control{Kind: proto.CtrlInputCounts, Counts: &c})
		}
	}
	p.links[sideUser] = NewLink(user, p.handlers(sideUser), log)
	p.links[sideSecure] = NewLink(secure, p.handlers(sideSecure), log.With("helper", "secure"))
	return p
}

// handlers passes on what arrives from the helper on side s while it is the video side; the secure helper's CONTROL
// desktop and elevated_front decide the sides.
func (p *Pair) handlers(s side) Handlers {
	return Handlers{
		OnVideo: func(f *proto.VideoFrame) {
			if p.isActive(s) && p.h.OnVideo != nil {
				p.h.OnVideo(f)
			}
		},
		OnControl: func(c *proto.Control) {
			switch c.Kind {
			case proto.CtrlInputCounts:
				p.counts.answered(s, *c.Counts)
				return
			case proto.CtrlDesktop:
				if s == sideSecure {
					p.mu.Lock()
					p.secureDesk = *c.Active
					p.mu.Unlock()
					p.update()
				}
				return
			case proto.CtrlElevatedFront:
				if s == sideSecure {
					p.mu.Lock()
					p.elevated = *c.Active
					p.mu.Unlock()
					p.update()
				}
				return
			case proto.CtrlInputBlocked:
				// While the secure helper takes the input, the user helper's input is not what reaches the host:
				// the notice is held back (passBlocked)
				if s == sideUser {
					p.mu.Lock()
					p.userBlocked = *c.Active
					p.mu.Unlock()
					p.passBlocked()
				}
				return
			case proto.CtrlInputScene:
				p.mu.Lock()
				p.scene[s] = c.Scene
				p.mu.Unlock()
			case proto.CtrlCaptureClosed:
				// Stopped at the computer: it is passed on whatever the video side is now (a UAC prompt can come up at
				// the same moment). The server first notes that sharing is stopped, then calls CaptureClosed and
				// SetCapture(false), which stop both helpers. Not before that: a client that connects or leaves in
				// between would start the capture again
				p.mu.Lock()
				p.closing, p.closer = true, s
				p.mu.Unlock()
				if p.h.OnControl != nil {
					p.h.OnControl(c)
				}
				p.mu.Lock()
				p.closing = false
				p.mu.Unlock()
				return
			case proto.CtrlSecureInputRefused:
				// The refusal comes from the helper that took the input: passed on from the input side too, whatever
				// the video side is (decided 2026-12-22: while an elevated window is in front, the secure helper takes
				// the input but the video stays the user helper's, and the refusal used to be dropped here)
				p.mu.Lock()
				pass := p.active == s || p.input == s
				p.mu.Unlock()
				if pass && p.h.OnControl != nil {
					p.h.OnControl(c)
				}
				return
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
				p.elevated = false
				p.scene[sideSecure] = ""
				p.mu.Unlock()
			}
			if s == sideUser && !st.Connected {
				p.mu.Lock()
				p.scene[sideUser] = ""
				p.userBlocked = false
				p.sentBlocked = false // the server forgets input_blocked when the helper disconnects
				clear(p.held)
				p.mu.Unlock()
			}
			if !p.update() && p.isActive(s) {
				p.tellStatus()
			}
			if !st.Connected {
				p.counts.gone(s)
			}
		},
		OnCaptureStart: func() {
			if p.isActive(s) && p.h.OnCaptureStart != nil {
				p.h.OnCaptureStart()
			}
		},
	}
}

// tellStatus tells the server the present status.
func (p *Pair) tellStatus() {
	st := p.Status()
	if !st.Connected {
		p.counts.forget()
	}
	if p.h.OnStatus != nil {
		p.h.OnStatus(st)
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

// captureWanted reports whether the helper on side s should capture (called with mu held): the video side, and the
// secure helper while it is the input side (its injection follows the monitor its y2-wincap reports).
func (p *Pair) captureWanted(s side) bool {
	return p.want && (p.active == s || (s == sideSecure && p.input == sideSecure))
}

// setCaptures brings both links' capture in line with captureWanted, stopping before starting (so that a switch does
// not run two captures longer than needed). quiet logs the starts and stops at Debug (switches are not logged).
func (p *Pair) setCaptures(wantUser, wantSecure, quiet bool) {
	want := [2]bool{sideUser: wantUser, sideSecure: wantSecure}
	for s, w := range want {
		if !w {
			p.links[s].setCapture(false, quiet)
		}
	}
	for s, w := range want {
		if w {
			p.links[s].setCapture(true, quiet)
		}
	}
}

// update moves the video and input sides to where they should be now and reports whether the video side changed
// (the server was then told the new status). A change of either side releases what is held on the old input side;
// when the input moves to the secure helper, the keys pressed through the user helper are released through the secure
// helper too, as UIPI drops the user helper's releases once an elevated window is in front. A change of the video side
// (a desktop switch) also starts the drop of key presses and text (switchDrop), tells the server the new status and
// scene, and asks for a keyframe.
func (p *Pair) update() bool {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	p.mu.Lock()
	secureUp := p.links[sideSecure].Status().Connected
	nextVideo := sideUser
	if p.secureDesk && secureUp {
		nextVideo = sideSecure
	}
	nextInput := nextVideo
	if nextVideo == sideUser && p.elevated && secureUp {
		nextInput = sideSecure
	}
	oldVideo, oldInput := p.active, p.input
	if nextVideo == oldVideo && nextInput == oldInput {
		p.mu.Unlock()
		p.passBlocked()
		return false
	}
	p.active, p.input = nextVideo, nextInput
	videoChanged := nextVideo != oldVideo
	if videoChanged {
		p.dropUntil = p.now().Add(switchDrop)
	}
	var held []string
	if oldInput == sideUser && nextInput == sideSecure {
		held = slices.Sorted(maps.Keys(p.held))
	}
	if oldInput != nextInput {
		clear(p.held)
	}
	wantUser, wantSecure := p.captureWanted(sideUser), p.captureWanted(sideSecure)
	scene := p.scene[sideUser]
	p.mu.Unlock()

	_ = p.links[oldInput].Send(&proto.Control{Kind: proto.CtrlReleaseAll})
	for _, code := range held {
		_ = p.links[sideSecure].Send(&proto.Key{Code: code, Down: false})
	}
	p.setCaptures(wantUser, wantSecure, true)
	if videoChanged {
		if nextVideo == sideSecure {
			scene = proto.SceneLocked // the secure helper's desktop is the lock screen or a UAC prompt
		}
		p.tellStatus()
		if scene != "" && p.h.OnControl != nil {
			p.h.OnControl(&proto.Control{Kind: proto.CtrlInputScene, Scene: scene})
		}
		p.links[nextVideo].RequestKeyframe()
	}
	p.passBlocked()
	return videoChanged
}

// passBlocked tells the server the user helper's input_blocked state when it changes, held back (false) while the
// secure helper is the input side: then the input does reach the elevated window.
func (p *Pair) passBlocked() {
	p.mu.Lock()
	blocked := p.userBlocked && p.input == sideUser
	if blocked == p.sentBlocked {
		p.mu.Unlock()
		return
	}
	p.sentBlocked = blocked
	p.mu.Unlock()
	if p.h.OnControl != nil {
		p.h.OnControl(&proto.Control{Kind: proto.CtrlInputBlocked, Active: &blocked})
	}
}

// dropping reports whether m is a key press or committed text within switchDrop of a desktop switch.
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

// inputLink returns the input side's link and records a key sent through the user helper.
func (p *Pair) inputLink(k *proto.Key) *Link {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k != nil && p.input == sideUser {
		if k.Down {
			p.held[k.Code] = true
		} else {
			delete(p.held, k.Code)
		}
	}
	return p.links[p.input]
}

// Send sends a message. Input (pointer, keys, committed text, release_all) goes to the input side; clipboard messages
// to the user helper; the host layout and input_counts_request to both; anything else to the video side. Key presses and committed text within
// switchDrop of a desktop switch are dropped (nil error: the drop is not logged).
func (p *Pair) Send(m proto.Message) error {
	switch v := m.(type) {
	case *proto.ClipControl, *proto.ClipData:
		return p.links[sideUser].Send(m)
	case *proto.Control:
		switch v.Kind {
		case proto.CtrlHostLayout:
			act := p.activeLink()
			for _, l := range p.links {
				if l != act {
					_ = l.Send(m)
				}
			}
			return act.Send(m)
		case proto.CtrlReleaseAll:
			return p.inputLink(nil).Send(m)
		case proto.CtrlInputCountsRequest:
			return p.counts.request(func(s side) error { return p.links[s].Send(m) })
		}
		return p.activeLink().Send(m)
	case *proto.Key:
		if p.dropping(m) {
			return nil
		}
		return p.inputLink(v).Send(m)
	case *proto.Motion, *proto.Button, *proto.Wheel, *proto.Text:
		if p.dropping(m) {
			return nil
		}
		return p.inputLink(nil).Send(m)
	}
	return p.activeLink().Send(m)
}

// SendKey sends a KEY to the input side (see Link.SendKey), dropping a key press within switchDrop of a desktop switch.
func (p *Pair) SendKey(k *proto.Key, source string) error {
	if p.dropping(k) {
		return nil
	}
	return p.inputLink(k).SendKey(k, source)
}

// RequestKeyframe asks the video side for a keyframe.
func (p *Pair) RequestKeyframe() { p.activeLink().RequestKeyframe() }

// SetCapture sets whether screen capture is wanted; the video side captures (and the secure helper while it is the
// input side). The video side logs it as a Link does; the other one quietly.
func (p *Pair) SetCapture(want bool) {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	p.mu.Lock()
	p.want = want
	if !want {
		p.userBlocked, p.sentBlocked = false, false // the server and the user helper forget it when sharing stops
	}
	wantUser, wantSecure := p.captureWanted(sideUser), p.captureWanted(sideSecure)
	act := p.active
	p.mu.Unlock()
	want2 := [2]bool{sideUser: wantUser, sideSecure: wantSecure}
	p.links[act].SetCapture(want2[act])
	other := sideSecure
	if act == sideSecure {
		other = sideUser
	}
	p.links[other].setCapture(want2[other], true)
}

// CaptureClosed records that a helper's capture was closed from outside (Link.CaptureClosed): while the server handles
// capture_closed, that of the helper that sent it, otherwise the video side's. In the first case no capture is wanted any
// more, so that a switch between the desktops does not start it before the server's SetCapture(false).
func (p *Pair) CaptureClosed() {
	p.switchMu.Lock()
	defer p.switchMu.Unlock()
	p.mu.Lock()
	s := p.active
	if p.closing {
		s, p.want = p.closer, false
	}
	p.mu.Unlock()
	p.links[s].CaptureClosed()
}

// BeginShutdown tells both links that the gateway is shutting down.
func (p *Pair) BeginShutdown() {
	for _, l := range p.links {
		l.BeginShutdown()
	}
}

// Status is the video side's status. The host layout comes from the user helper while it is connected, so that a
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
