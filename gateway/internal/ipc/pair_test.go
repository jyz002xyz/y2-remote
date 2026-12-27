package ipc

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// twoWayHelper is a helper that accepts a single connection, reports each message it receives as a short label
// ("key:down", "key:up", "text", "clip" or the CONTROL kind) and can send messages to the gateway.
type twoWayHelper struct {
	got   chan string
	conns chan *proto.Conn
	conn  *proto.Conn
	stop  func()
}

func newTwoWayHelper(t *testing.T, path string, caps []string) *twoWayHelper {
	t.Helper()
	l, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &twoWayHelper{got: make(chan string, 64), conns: make(chan *proto.Conn, 1)}
	go func() {
		nc, err := proto.AcceptChecked(l)
		if err != nil {
			return
		}
		c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleHelper, Platform: proto.PlatformMock, Capabilities: caps}, 3*time.Second)
		if err != nil {
			nc.Close()
			return
		}
		h.conns <- c
		for {
			m, err := c.Recv()
			if err != nil {
				close(h.got)
				return
			}
			switch v := m.(type) {
			case *proto.Key:
				h.got <- map[bool]string{true: "key:down", false: "key:up"}[v.Down]
			case *proto.Text:
				h.got <- "text"
			case *proto.Motion:
				h.got <- "motion"
			case *proto.Button:
				h.got <- fmt.Sprintf("button:%d", v.Buttons)
			case *proto.ClipControl:
				h.got <- "clip"
			case *proto.Control:
				h.got <- v.Kind
			}
		}
	}()
	h.stop = func() {
		l.Close()
		if h.conn != nil {
			h.conn.Close()
		}
	}
	t.Cleanup(h.stop)
	return h
}

// send sends m to the gateway (waiting for the connection the first time).
func (h *twoWayHelper) send(t *testing.T, m proto.Message) {
	t.Helper()
	if h.conn == nil {
		select {
		case h.conn = <-h.conns:
		case <-time.After(3 * time.Second):
			t.Fatal("the gateway did not connect")
		}
	}
	if err := h.conn.Send(m); err != nil {
		t.Fatal(err)
	}
}

// pairRecorder records what the Pair passes on to the server.
type pairRecorder struct {
	mu     sync.Mutex
	video  []byte // first data byte of each frame passed on
	ctl    []string
	status []Status
	ch     chan struct{}

	onClosed func() // runs for capture_closed
}

func (r *pairRecorder) handlers() Handlers {
	poke := func() {
		select {
		case r.ch <- struct{}{}:
		default:
		}
	}
	return Handlers{
		OnVideo: func(f *proto.VideoFrame) {
			r.mu.Lock()
			r.video = append(r.video, f.Data[len(f.Data)-1])
			r.mu.Unlock()
			poke()
		},
		OnControl: func(c *proto.Control) {
			if c.Kind == proto.CtrlCaptureClosed && r.onClosed != nil {
				r.onClosed()
			}
			r.mu.Lock()
			s := c.Kind
			if c.Kind == proto.CtrlInputScene {
				s += ":" + c.Scene
			}
			if c.Kind == proto.CtrlInputBlocked {
				s += map[bool]string{true: ":true", false: ":false"}[*c.Active]
			}
			r.ctl = append(r.ctl, s)
			r.mu.Unlock()
			poke()
		},
		OnStatus: func(st Status) {
			r.mu.Lock()
			r.status = append(r.status, st)
			r.mu.Unlock()
			poke()
		},
	}
}

// waitFor waits until cond holds (checked under the recorder's lock).
func (r *pairRecorder) waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		r.mu.Lock()
		ok := cond()
		r.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-r.ch:
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func frame(b byte) *proto.VideoFrame {
	return &proto.VideoFrame{Keyframe: false, Data: []byte{0, 0, 0, 1, 0x41, b}}
}

func setSwitchDrop(t *testing.T, d time.Duration) {
	old := switchDrop
	switchDrop = d
	t.Cleanup(func() { switchDrop = old })
}

type pairTest struct {
	p              *Pair
	rec            *pairRecorder
	user, secure   *twoWayHelper
	userP, secureP string
}

func startPair(t *testing.T) *pairTest {
	t.Helper()
	dir := t.TempDir()
	pt := &pairTest{rec: &pairRecorder{ch: make(chan struct{}, 1)},
		userP: filepath.Join(dir, "run", "user.sock"), secureP: filepath.Join(dir, "run", "secure.sock")}
	pt.user = newTwoWayHelper(t, pt.userP, []string{proto.CapCaptureOnDemand, proto.CapClipboard, proto.CapSecureInput,
		proto.CapTextInput})
	pt.secure = newTwoWayHelper(t, pt.secureP, []string{proto.CapCaptureOnDemand, proto.CapSecureInput,
		proto.CapSecureDesktop, proto.CapTextInput})
	pt.p = NewPair(pt.userP, pt.secureP, pt.rec.handlers(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pt.p.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(3 * time.Second); ; {
		if pt.p.links[sideUser].Status().Connected && pt.p.links[sideSecure].Status().Connected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the pair did not connect to both helpers")
		}
		time.Sleep(5 * time.Millisecond)
	}
	return pt
}

func (pt *pairTest) activeIs(s side) func() bool { return func() bool { return pt.p.isActive(s) } }

// The secure helper takes over video, input, scene and capture while its desktop is the input desktop, and gives
// them back when it is not
func TestPairSwitchesOnDesktop(t *testing.T) {
	// long enough for the checks of the switch (each waits 200 ms for nothing more) to end within it
	setSwitchDrop(t, 1500*time.Millisecond)
	pt := startPair(t)
	pt.p.SetCapture(true)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
	none(t, pt.secure.got)

	pt.user.send(t, frame(1))
	pt.secure.send(t, frame(2)) // not active: dropped
	pt.rec.waitFor(t, "the user helper's frame", func() bool { return len(pt.rec.video) == 1 })

	// Lock screen: the secure helper's desktop becomes the input desktop
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
	expectSeq(t, pt.user.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
	expectSeq(t, pt.secure.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
	pt.rec.waitFor(t, "the locked scene", func() bool {
		return len(pt.rec.ctl) > 0 && pt.rec.ctl[len(pt.rec.ctl)-1] == "input_scene:locked"
	})
	if st := pt.p.Status(); !st.Connected || !st.Hello.Has(proto.CapSecureDesktop) {
		t.Fatalf("status after the switch: %+v", st)
	}

	// Within switchDrop: key presses and text are dropped, key releases are sent
	if err := pt.p.SendKey(&proto.Key{Code: "KeyA", Down: true}, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	if err := pt.p.Send(&proto.Text{Text: "secret"}); err != nil {
		t.Fatal(err)
	}
	if err := pt.p.SendKey(&proto.Key{Code: "KeyA", Down: false}, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.secure.got, "key:up")
	time.Sleep(1500 * time.Millisecond)
	if err := pt.p.SendKey(&proto.Key{Code: "KeyB", Down: true}, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	if err := pt.p.Send(&proto.Text{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.secure.got, "key:down", "text")
	none(t, pt.user.got)

	// Video and scenes come from the secure helper now; the user helper's are kept for later
	pt.user.send(t, frame(3))
	pt.user.send(t, &proto.Control{Kind: proto.CtrlInputScene, Scene: proto.ScenePassword})
	pt.secure.send(t, frame(4))
	pt.rec.waitFor(t, "the secure helper's frame", func() bool { return len(pt.rec.video) == 2 })
	if pt.rec.video[1] != 4 {
		t.Fatalf("frames passed on: %v", pt.rec.video)
	}

	// The clipboard stays with the user helper
	if err := pt.p.Send(&proto.ClipControl{Kind: proto.ClipPolicyKind, Policy: &proto.ClipPolicy{ToHost: []string{}, ToClient: []string{},
		MaxText: 1, MaxImage: 1, MaxFile: 1, MaxFiles: 1, MaxTotal: 1, Rate: proto.MinClipRate}}); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.user.got, "clip")

	// Unlocked: back to the user helper, whose last scene is passed on again
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(false)})
	expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
	pt.rec.waitFor(t, "the user helper's scene", func() bool {
		return pt.rec.ctl[len(pt.rec.ctl)-1] == "input_scene:password"
	})
	if err := pt.p.Send(&proto.Text{Text: "typed for the lock screen"}); err != nil {
		t.Fatal(err)
	}
	none(t, pt.user.got)
	for _, c := range pt.rec.ctl {
		if c == proto.CtrlDesktop {
			t.Fatal("CONTROL desktop was passed on to the server")
		}
	}
}

// When the secure helper goes away while active, the user helper takes over again
func TestPairSecureHelperLost(t *testing.T) {
	pt := startPair(t)
	pt.p.SetCapture(true)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
	pt.rec.waitFor(t, "the switch to the secure helper", pt.activeIs(sideSecure))
	expectSeq(t, pt.user.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)

	pt.secure.stop()
	pt.rec.waitFor(t, "the switch back", pt.activeIs(sideUser))
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
	if st := pt.p.Status(); !st.Connected || st.Hello.Has(proto.CapSecureDesktop) {
		t.Fatalf("status: %+v", st)
	}
}

// A desktop report while the secure helper is inactive and the user helper's own desktop report are not switches;
// the host layout goes to both helpers
func TestPairHostLayoutToBoth(t *testing.T) {
	pt := startPair(t)
	if err := pt.p.Send(&proto.Control{Kind: proto.CtrlHostLayout, Layout: "jp"}); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.user.got, proto.CtrlHostLayout)
	expectSeq(t, pt.secure.got, proto.CtrlHostLayout)
	pt.user.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(false)})
	time.Sleep(100 * time.Millisecond)
	if !pt.p.isActive(sideUser) {
		t.Fatal("switched without the secure helper's desktop")
	}
}

func (r *pairRecorder) lastCtl() string {
	if len(r.ctl) == 0 {
		return ""
	}
	return r.ctl[len(r.ctl)-1]
}

// Decision D25: while the secure helper reports an elevated window in front of the normal desktop, input goes to it
// (no drop: the same desktop), keys pressed through the user helper are released through it, the secure helper
// captures too but only the user helper's video is passed on, and the user helper's input_blocked notice is held back
func TestPairElevatedFront(t *testing.T) {
	// long enough for the checks after the switch (each waits 200 ms for nothing more) to end within it
	setSwitchDrop(t, 1500*time.Millisecond)
	pt := startPair(t)
	pt.p.SetCapture(true)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
	pt.user.send(t, &proto.Control{Kind: proto.CtrlInputBlocked, Active: ptr(true)})
	pt.rec.waitFor(t, "the blocked notice", func() bool { return pt.rec.lastCtl() == "input_blocked:true" })
	if err := pt.p.SendKey(&proto.Key{Code: "ShiftLeft", Down: true}, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.user.got, "key:down")

	pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(true)})
	expectSeq(t, pt.user.got, proto.CtrlReleaseAll)
	expectSeq(t, pt.secure.got, "key:up", proto.CtrlCaptureStart)
	pt.rec.waitFor(t, "the notice held back", func() bool { return pt.rec.lastCtl() == "input_blocked:false" })
	if !pt.p.isActive(sideUser) {
		t.Fatal("the video side moved to the secure helper")
	}
	if err := pt.p.Send(&proto.Text{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := pt.p.Send(&proto.Motion{X: 0.5, Y: 0.5}); err != nil {
		t.Fatal(err)
	}
	if err := pt.p.SendKey(&proto.Key{Code: "KeyA", Down: true}, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.secure.got, "text", "motion", "key:down")
	none(t, pt.user.got)
	pt.secure.send(t, frame(8)) // not passed on: the user helper's video is shown
	pt.user.send(t, frame(9))
	pt.rec.waitFor(t, "the user helper's frame", func() bool { return len(pt.rec.video) == 1 })
	if pt.rec.video[0] != 9 {
		t.Fatalf("frames passed on: %v", pt.rec.video)
	}

	// A UAC prompt over the elevated window: a desktop switch (video too, with the drop)
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
	expectSeq(t, pt.user.got, proto.CtrlCaptureStop)
	expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlKeyframeRequest)
	pt.rec.waitFor(t, "the locked scene", func() bool { return pt.rec.lastCtl() == "input_scene:locked" })
	// Back to the elevated window: video from the user helper, input still to the secure helper, after the drop
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(false)})
	expectSeq(t, pt.secure.got, proto.CtrlReleaseAll)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
	if err := pt.p.Send(&proto.Text{Text: "typed for the UAC prompt"}); err != nil {
		t.Fatal(err)
	}
	none(t, pt.secure.got)
	time.Sleep(1500 * time.Millisecond)
	if err := pt.p.Send(&proto.Text{Text: "y"}); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.secure.got, "text")

	// The elevated window goes away: input back to the user helper, the secure helper stops capturing, and the user
	// helper's own notice state counts again
	pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(false)})
	expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
	pt.rec.waitFor(t, "the notice again", func() bool { return pt.rec.lastCtl() == "input_blocked:true" })
	pt.user.send(t, &proto.Control{Kind: proto.CtrlInputBlocked, Active: ptr(false)})
	pt.rec.waitFor(t, "the notice cleared", func() bool { return pt.rec.lastCtl() == "input_blocked:false" })
	if err := pt.p.Send(&proto.Text{Text: "z"}); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, pt.user.got, "text")
	for _, c := range pt.rec.ctl {
		if c == proto.CtrlElevatedFront {
			t.Fatal("CONTROL elevated_front was passed on to the server")
		}
	}
}

// TestPairSecureInputRefused: the refusal is passed on from the helper that takes the input, also while the video
// stays the user helper's (an elevated window in front; decided 2026-12-22), and still from the video side; the secure
// helper's refusal is not passed on while it is neither.
func TestPairSecureInputRefused(t *testing.T) {
	pt := startPair(t)
	pt.p.SetCapture(true)
	expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
	count := func() int {
		pt.rec.mu.Lock()
		defer pt.rec.mu.Unlock()
		n := 0
		for _, c := range pt.rec.ctl {
			if c == proto.CtrlSecureInputRefused {
				n++
			}
		}
		return n
	}
	settle := func(want int, what string) {
		t.Helper()
		time.Sleep(200 * time.Millisecond)
		if n := count(); n != want {
			t.Fatalf("%s: %d refusals passed on, want %d", what, n, want)
		}
	}
	refused := func() *proto.Control { return &proto.Control{Kind: proto.CtrlSecureInputRefused} }

	pt.secure.send(t, refused())
	settle(0, "the secure helper, neither the input nor the video side")
	pt.user.send(t, refused())
	settle(1, "the user helper, the video and input side")

	pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(true)})
	expectSeq(t, pt.user.got, proto.CtrlReleaseAll)
	expectSeq(t, pt.secure.got, proto.CtrlCaptureStart)
	if !pt.p.isActive(sideUser) {
		t.Fatal("the video side moved to the secure helper")
	}
	pt.secure.send(t, refused())
	settle(2, "the secure helper, the input side while the video is the user helper's")
	pt.user.send(t, refused())
	settle(3, "the user helper, still the video side")

	pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(false)})
	expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
	pt.secure.send(t, refused())
	settle(3, "the secure helper after the elevated window went away")
}

// sendClick sends a left click (press, then release) through the Pair.
func sendClick(t *testing.T, p *Pair) {
	t.Helper()
	for _, b := range []uint8{proto.ButtonLeft, 0} {
		if err := p.Send(&proto.Button{X: 0.5, Y: 0.5, Buttons: b}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestPairInputDuringUAC: while a UAC prompt is up (the secure helper's desktop is the input desktop), every kind of
// input reaches the secure helper once the switch drop is over, the button release included, and nothing reaches the
// user helper; also when the prompt appears while an elevated window is in front, and when the secure helper then
// reports that nothing elevated is in front (it reports false while its own desktop is the input desktop).
func TestPairInputDuringUAC(t *testing.T) {
	setSwitchDrop(t, 300*time.Millisecond)
	for _, tc := range []struct {
		name     string
		elevated bool
	}{{"plain UAC prompt", false}, {"UAC prompt over an elevated window", true}} {
		t.Run(tc.name, func(t *testing.T) {
			pt := startPair(t)
			pt.p.SetCapture(true)
			expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
			if tc.elevated {
				pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(true)})
				expectSeq(t, pt.user.got, proto.CtrlReleaseAll)
				expectSeq(t, pt.secure.got, proto.CtrlCaptureStart)
			}
			pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
			if tc.elevated {
				expectSeq(t, pt.user.got, proto.CtrlCaptureStop)
				// already capturing as the input side; the input side does not change
				expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlKeyframeRequest)
				pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(false)})
				none(t, pt.secure.got)
				none(t, pt.user.got)
			} else {
				expectSeq(t, pt.user.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
				expectSeq(t, pt.secure.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
			}
			pt.rec.waitFor(t, "the locked scene", func() bool { return pt.rec.lastCtl() == "input_scene:locked" })
			if !pt.p.isActive(sideSecure) {
				t.Fatal("the video side is not the secure helper")
			}
			time.Sleep(350 * time.Millisecond) // after the switch drop
			if err := pt.p.Send(&proto.Motion{X: 0.4, Y: 0.6}); err != nil {
				t.Fatal(err)
			}
			sendClick(t, pt.p)
			for _, k := range []bool{true, false} {
				if err := pt.p.SendKey(&proto.Key{Code: "Enter", Down: k}, proto.KeySourceDirect); err != nil {
					t.Fatal(err)
				}
			}
			if err := pt.p.Send(&proto.Text{Text: "pw"}); err != nil {
				t.Fatal(err)
			}
			expectSeq(t, pt.secure.got, "motion", fmt.Sprintf("button:%d", proto.ButtonLeft), "button:0", "key:down", "key:up", "text")
			none(t, pt.user.got)

			// The prompt is answered: back to the user helper (no elevated window in front any more)
			pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(false)})
			expectSeq(t, pt.secure.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
			expectSeq(t, pt.user.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
			time.Sleep(350 * time.Millisecond)
			sendClick(t, pt.p)
			expectSeq(t, pt.user.got, fmt.Sprintf("button:%d", proto.ButtonLeft), "button:0")
			none(t, pt.secure.got)
		})
	}
}

// Sharing stopped at the computer ends the capture of both helpers and reaches the server, also when the secure helper
// took over in the same moment; asking again starts it again
func TestPairCaptureClosed(t *testing.T) {
	setSwitchDrop(t, 0)
	closed := func(pt *pairTest) {
		t.Helper()
		pt.rec.onClosed = func() { // as the server does, once it noted that sharing is stopped
			pt.p.SetCapture(false)
		}
		pt.user.send(t, &proto.Control{Kind: proto.CtrlCaptureClosed, Reason: proto.CaptureClosedExternal})
		pt.rec.waitFor(t, "capture_closed", func() bool { return pt.rec.lastCtl() == proto.CtrlCaptureClosed })
	}
	t.Run("an elevated window in front", func(t *testing.T) {
		pt := startPair(t)
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		pt.secure.send(t, &proto.Control{Kind: proto.CtrlElevatedFront, Active: ptr(true)})
		expectSeq(t, pt.user.got, proto.CtrlReleaseAll)
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStart)
		closed(pt)
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStop)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStop) // it may have started again meanwhile
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStart)
	})
	t.Run("a client connects at the same moment", func(t *testing.T) {
		pt := startPair(t)
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		pt.rec.onClosed = func() {
			pt.p.SetCapture(true) // the server did not note yet that sharing is stopped
			pt.p.SetCapture(false)
		}
		pt.user.send(t, &proto.Control{Kind: proto.CtrlCaptureClosed, Reason: proto.CaptureClosedExternal})
		pt.rec.waitFor(t, "capture_closed", func() bool { return pt.rec.lastCtl() == proto.CtrlCaptureClosed })
		expectSeq(t, pt.user.got, proto.CtrlCaptureStop)
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		pt.p.SetCapture(false)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStop)
	})
	t.Run("a UAC prompt before the server is done", func(t *testing.T) {
		pt := startPair(t)
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		pt.rec.onClosed = func() {
			pt.p.mu.Lock()
			pt.p.secureDesk = true
			pt.p.mu.Unlock()
			pt.p.update()
			pt.p.SetCapture(false)
		}
		pt.user.send(t, &proto.Control{Kind: proto.CtrlCaptureClosed, Reason: proto.CaptureClosedExternal})
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest, proto.CtrlCaptureStop)
		none(t, pt.secure.got)
	})
	t.Run("a UAC prompt at the same moment", func(t *testing.T) {
		pt := startPair(t)
		pt.p.SetCapture(true)
		expectSeq(t, pt.user.got, proto.CtrlCaptureStart)
		pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(true)})
		expectSeq(t, pt.user.got, proto.CtrlReleaseAll, proto.CtrlCaptureStop)
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStart, proto.CtrlKeyframeRequest)
		closed(pt)
		expectSeq(t, pt.secure.got, proto.CtrlCaptureStop)
		pt.secure.send(t, &proto.Control{Kind: proto.CtrlDesktop, Active: ptr(false)})
		expectSeq(t, pt.secure.got, proto.CtrlReleaseAll)
		expectSeq(t, pt.user.got, proto.CtrlKeyframeRequest) // of the switch; no capture_start after the prompt
		none(t, pt.user.got)
	})
}

func ptr[T any](v T) *T { return &v }
