package ipc

import (
	"context"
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
			r.mu.Lock()
			s := c.Kind
			if c.Kind == proto.CtrlInputScene {
				s += ":" + c.Scene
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

func ptr[T any](v T) *T { return &v }
