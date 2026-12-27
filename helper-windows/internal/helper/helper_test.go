package helper

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeEncoder emits one keyframe and some metadata, then waits for the end of the capture.
type fakeEncoder struct {
	onMeta    func(cursor.Event)
	keyframes *atomic.Int32
	refreshes *atomic.Int32
	err       error // Run fails with it at once
}

func (e *fakeEncoder) Run(ctx context.Context, out func(video.Frame) error) error {
	if e.err != nil {
		return e.err
	}
	e.onMeta(cursor.Monitor{Left: 0, Top: 0, Width: 1280, Height: 720})
	e.onMeta(cursor.Format{Width: 1280, Height: 720})
	px := make([]byte, 4*4*4)
	for i := range px {
		px[i] = 0x80
	}
	e.onMeta(cursor.Shape{ID: 11, Width: 4, Height: 4, RGBA: px})
	e.onMeta(cursor.State{Visible: true, ShapeID: 11, X: 640, Y: 360})
	if err := out(video.Frame{Data: []byte{0, 0, 0, 1, 0x65, 0x88}, Keyframe: true, PTSMicro: 1}); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}
func (e *fakeEncoder) RequestKeyframe() { e.keyframes.Add(1) }
func (e *fakeEncoder) ResendCursor()    {}
func (e *fakeEncoder) Refresh()         { e.refreshes.Add(1) }

type fakeSender struct {
	mu   sync.Mutex
	sent []input.Event
}

func (f *fakeSender) Send(ev []input.Event) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, ev...)
	return nil
}
func (f *fakeSender) Screens() (input.Rect, input.Rect, error) {
	r := input.Rect{Width: 1280, Height: 720}
	return r, r, nil
}
func (f *fakeSender) CapsLock() bool { return false }
func (f *fakeSender) take() []input.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.sent
	f.sent = nil
	return out
}

type fakeClipboard struct {
	mu       sync.Mutex
	writes   int
	cleared  int
	clearAll []bool // the all argument of every ClearIfOwned call
}

func (f *fakeClipboard) WriteText(string) error { f.mu.Lock(); f.writes++; f.mu.Unlock(); return nil }
func (f *fakeClipboard) ClearIfOwned(all bool) (bool, error) {
	f.mu.Lock()
	f.cleared++
	f.clearAll = append(f.clearAll, all)
	f.mu.Unlock()
	return true, nil
}

// syncBuffer is a log destination safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type rig struct {
	t      *testing.T
	h      *Helper
	gw     *ipc.Conn
	msgs   chan ipc.Message
	sender *fakeSender
	clip   *fakeClipboard
	logs   *syncBuffer
	kf     *atomic.Int32
	rf     *atomic.Int32 // refresh commands
	done   chan struct{}
	cancel context.CancelFunc
	caps   []string // what the gateway declares at the next connect
	// skipped holds the messages expect passed over, in order (the helper sends some concurrently)
	skipped []ipc.Message
}

func skipWithoutWindowsPlatform(t *testing.T) {
	t.Helper()
	h := ipc.Hello{Role: ipc.RoleHelper, Platform: ipc.PlatformWindows}
	if err := h.Validate(); err != nil {
		t.Fatalf("ipc does not accept HELLO platform %q: %v", ipc.PlatformWindows, err)
	}
}

func newRig(t *testing.T, mod func(*Config)) *rig {
	t.Helper()
	skipWithoutWindowsPlatform(t)
	r := &rig{t: t, msgs: make(chan ipc.Message, 64), sender: &fakeSender{}, clip: &fakeClipboard{},
		logs: &syncBuffer{}, kf: &atomic.Int32{}, rf: &atomic.Int32{}, done: make(chan struct{})}
	cfg := Config{
		Log: slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		NewEncoder: func(on func(cursor.Event)) Encoder {
			return &fakeEncoder{onMeta: on, keyframes: r.kf, refreshes: r.rf}
		},
		Sender:       r.sender,
		Clipboard:    r.clip,
		DetectLayout: func() (string, string) { return ipc.LayoutJP, "test" },
	}
	if mod != nil {
		mod(&cfg)
	}
	r.h = New(cfg)
	r.connect()
	t.Cleanup(func() {
		r.cancel()
		r.gw.Close()
		<-r.done
	})
	return r
}

func (r *rig) connect() {
	r.t.Helper()
	a, b := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	msgs, done := r.msgs, r.done
	go func() { defer close(done); _ = r.h.Serve(ctx, a) }()
	gw, err := ipc.Handshake(b, ipc.Hello{Role: ipc.RoleGateway, Capabilities: r.caps}, 2*time.Second)
	if err != nil {
		r.t.Fatal(err)
	}
	r.gw = gw
	go func() {
		for {
			m, err := gw.Recv()
			if err != nil {
				close(msgs)
				return
			}
			msgs <- m
		}
	}()
}

// A failed capture is told to a gateway that understands no_picture, before the connection is closed; an older gateway
// only sees the connection end
func TestNoPictureFailed(t *testing.T) {
	r := newRig(t, func(c *Config) {
		c.NewEncoder = func(func(cursor.Event)) Encoder { return &fakeEncoder{err: errors.New("y2-wincap ended")} }
	})
	told := func() (reasons []string) {
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		for m := range r.msgs { // until the connection ends
			if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlNoPicture {
				reasons = append(reasons, c.Reason)
			}
		}
		return reasons
	}
	if got := told(); len(got) != 0 {
		t.Fatalf("an older gateway got %v", got)
	}
	r.caps = []string{ipc.CapNoPicture}
	r.reconnect()
	if got := told(); len(got) != 1 || got[0] != ipc.NoPictureFailed {
		t.Fatalf("got %v", got)
	}
}

// reconnect connects the gateway again to the same helper, after its last connection ended (done).
func (r *rig) reconnect() {
	r.t.Helper()
	r.cancel()
	r.msgs, r.done = make(chan ipc.Message, 64), make(chan struct{})
	r.connect()
}

func (r *rig) send(m ipc.Message) {
	r.t.Helper()
	if err := r.gw.Send(m); err != nil {
		r.t.Fatal(err)
	}
}

// expect waits for a CONTROL of kind (other messages are skipped) and returns it.
func (r *rig) expect(kind string) *ipc.Control {
	r.t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m, ok := <-r.msgs:
			if !ok {
				r.t.Fatalf("connection ended while waiting for %s", kind)
			}
			if c, isCtl := m.(*ipc.Control); isCtl && c.Kind == kind {
				return c
			}
			r.skipped = append(r.skipped, m)
		case <-deadline:
			r.t.Fatalf("no %s", kind)
		}
	}
}

// sync makes sure every message sent before has been handled (input_counts_request is answered in order).
func (r *rig) counts() ipc.InputCounts {
	r.t.Helper()
	r.send(&ipc.Control{Kind: ipc.CtrlInputCountsRequest})
	return *r.expect(ipc.CtrlInputCounts).Counts
}

func TestHelloAndCapture(t *testing.T) {
	r := newRig(t, nil)
	rem := r.gw.Remote()
	if rem.Platform != ipc.PlatformWindows || rem.HostLayout != ipc.LayoutJP || rem.Has(ipc.CapSecureDesktop) ||
		!rem.Has(ipc.CapSecureInput) || !rem.Has(ipc.CapInputCounts) || !rem.Has(ipc.CapCursorMetadata) {
		t.Fatalf("HELLO %+v", rem)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	tm := r.expect(ipc.CtrlTextMethod)
	if tm.Method != ipc.TextMethodKeyEvent || !slices.Equal(tm.Methods, []string{ipc.TextMethodKeyEvent, ipc.TextMethodClipboard}) {
		t.Fatalf("text_method %+v", tm)
	}
	if cm := r.expect(ipc.CtrlCursorMode); cm.Mode != ipc.CursorModeClient {
		t.Fatalf("cursor_mode %+v", cm)
	}
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene %+v", sc)
	}
	var gotFrame, gotShape, gotState, gotInfo bool
	deadline := time.After(3 * time.Second)
	queued := make(chan ipc.Message, len(r.skipped))
	for _, m := range r.skipped {
		queued <- m
	}
	r.skipped = nil
	for !(gotFrame && gotShape && gotState && gotInfo) {
		var m ipc.Message
		select {
		case m = <-queued:
		default:
			select {
			case v, ok := <-r.msgs:
				if !ok {
					t.Fatal("connection ended")
				}
				m = v
			case <-deadline:
				t.Fatalf("frame=%v shape=%v state=%v info=%v", gotFrame, gotShape, gotState, gotInfo)
			}
		}
		switch v := m.(type) {
		case *ipc.VideoFrame:
			gotFrame = v.Keyframe
		case *ipc.CursorShape:
			gotShape = v.ID == 11
		case *ipc.CursorState:
			gotState = v.Visible && v.ID == 11 && v.X == 0.5
		case *ipc.Control:
			if v.Kind == ipc.CtrlVideoInfo {
				gotInfo = v.Width == 1280 && v.Height == 720
			}
		}
	}
	r.send(&ipc.Control{Kind: ipc.CtrlKeyframeRequest})
	r.send(&ipc.Key{Code: "KeyA", Down: true})
	r.send(&ipc.Text{Text: "あa"})
	c := r.counts()
	if c.Keys != 1 || c.SecureInputSends != 0 || c.TextKeyEvent != 1 || c.TextKeyEventChars != 2 {
		t.Fatalf("counts %+v", c)
	}
	if r.kf.Load() != 1 {
		t.Fatal("keyframe request not passed on")
	}
	ev := r.sender.take()
	var units []uint16
	for _, e := range ev {
		if e.Flags&input.KeyUnicode != 0 && e.Flags&input.KeyUp == 0 {
			units = append(units, e.Scan)
		}
	}
	if !slices.Equal(units, []uint16{0x3042, 'a'}) {
		t.Fatalf("unicode units %x", units)
	}
	// keys from the key-input field are injected but never counted
	r.send(&ipc.Control{Kind: ipc.CtrlKeySource, Source: ipc.KeySourceKeyField})
	r.send(&ipc.Key{Code: "KeyC", Down: true})
	r.send(&ipc.Key{Code: "KeyC", Down: false})
	if c := r.counts(); c.Keys != 0 {
		t.Fatalf("key-input field counted: %+v", c)
	}
	if len(r.sender.take()) != 2 {
		t.Fatal("key-input field keys not injected")
	}
	r.send(&ipc.Control{Kind: ipc.CtrlKeySource, Source: ipc.KeySourceDirect})
	r.send(&ipc.Key{Code: "KeyC", Down: true})
	r.send(&ipc.Key{Code: "KeyC", Down: false})
	if c := r.counts(); c.Keys != 1 {
		t.Fatalf("direct keys not counted: %+v", c)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
	r.counts()
	if !strings.Contains(r.logs.String(), "keys=[(character)]") {
		t.Fatalf("release_all not logged: %s", r.logs.String())
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	r.send(&ipc.Key{Code: "KeyB", Down: true})
	if c := r.counts(); c.Keys != 0 {
		t.Fatalf("input counted while not sharing: %+v", c)
	}
}

func TestClipboardMethod(t *testing.T) {
	r := newRig(t, func(c *Config) { c.PasteSettle = time.Millisecond })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.expect(ipc.CtrlInputScene)
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodIBus})
	if tm := r.expect(ipc.CtrlTextMethod); tm.Method != ipc.TextMethodKeyEvent {
		t.Fatalf("unusable method was accepted: %+v", tm)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodClipboard})
	if tm := r.expect(ipc.CtrlTextMethod); tm.Method != ipc.TextMethodClipboard {
		t.Fatalf("text_method %+v", tm)
	}
	r.send(&ipc.Text{Text: "hello"})
	c := r.counts()
	if c.TextClipboard != 1 || c.TextClipboardChars != 5 {
		t.Fatalf("counts %+v", c)
	}
	r.clip.mu.Lock()
	writes := r.clip.writes
	r.clip.mu.Unlock()
	if writes != 1 || len(r.sender.take()) != 4 {
		t.Fatal("clipboard text not written and pasted")
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	r.counts()
	r.clip.mu.Lock()
	defer r.clip.mu.Unlock()
	if r.clip.cleared == 0 {
		t.Fatal("clipboard not cleared at the end of screen sharing")
	}
}

func TestPasswordScene(t *testing.T) {
	var password atomic.Bool
	r := newRig(t, func(c *Config) { c.PasswordFocused = func(bool) (bool, bool) { return password.Load(), true } })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.expect(ipc.CtrlInputScene)
	r.send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
	password.Store(true)
	const secret = "Pa55@word"
	r.send(&ipc.Key{Code: "KeyQ", Down: true})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.ScenePassword {
		t.Fatalf("scene %+v", sc)
	}
	r.send(&ipc.Text{Text: secret})
	r.send(&ipc.Text{Text: "パス"})
	r.expect(ipc.CtrlSecureInputRefused)
	r.send(&ipc.Text{Text: "x"})
	c := r.counts()
	if c != (ipc.InputCounts{SecureInputSends: 1}) {
		t.Fatalf("counts in a password field: %+v", c)
	}
	ev := r.sender.take()
	for _, e := range ev {
		if e.Flags&input.KeyUnicode != 0 {
			t.Fatal("Unicode key events used in a password field")
		}
	}
	if len(ev) == 0 {
		t.Fatal("nothing typed")
	}
	// back to normal: the scene is reported again and counting resumes
	password.Store(false)
	r.send(&ipc.Text{Text: "ok"})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene %+v", sc)
	}
	logs := r.logs.String()
	for _, bad := range []string{secret, "Pa55", "パス", "KeyQ", "TEXT seq=2", "TEXT seq=3", "bytes="} {
		if strings.Contains(logs, bad) {
			t.Fatalf("logs contain %q:\n%s", bad, logs)
		}
	}
}

// Committed text asks for a fresh answer about the password field: the client can have moved the focus just before
func TestTextLooksAtTheFieldNow(t *testing.T) {
	r := newRig(t, func(c *Config) { c.PasswordFocused = func(fresh bool) (bool, bool) { return fresh, true } })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
	r.send(&ipc.Text{Text: "a"})
	if c := r.counts(); c != (ipc.InputCounts{SecureInputSends: 1}) {
		t.Fatalf("counts %+v", c)
	}
}

// While it cannot be told whether the field is one for passwords, text does not go through the clipboard, and nothing is
// logged or counted. The scene changes only if that lasts
func TestPasswordFieldUnknown(t *testing.T) {
	var freshKnown, known atomic.Bool
	known.Store(true)
	freshKnown.Store(true)
	r := newRig(t, func(c *Config) {
		c.ForegroundPoll = 5 * time.Millisecond
		c.PasswordFocused = func(fresh bool) (bool, bool) {
			if fresh {
				return false, freshKnown.Load()
			}
			return false, known.Load()
		}
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene %+v", sc)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodClipboard})
	r.send(&ipc.Text{Text: "ab"})
	if c := r.counts(); c != (ipc.InputCounts{TextClipboard: 1, TextClipboardChars: 2}) {
		t.Fatalf("counts %+v", c)
	}
	before := strings.Count(r.logs.String(), "TEXT")
	check := func(what string) {
		t.Helper()
		r.sender.take()
		r.send(&ipc.Text{Text: "パス"})
		if c := r.counts(); c != (ipc.InputCounts{}) {
			t.Errorf("%s: counts %+v", what, c)
		}
		if ev := r.sender.take(); len(ev) != 4 || ev[0].Flags&input.KeyUnicode == 0 {
			t.Errorf("%s: sent %+v", what, ev)
		}
		r.clip.mu.Lock()
		if r.clip.writes != 1 {
			t.Errorf("%s: written to the clipboard", what)
		}
		r.clip.mu.Unlock()
		if n := strings.Count(r.logs.String(), "TEXT"); n != before {
			t.Errorf("%s: logged", what)
		}
	}
	freshKnown.Store(false)
	r.skipped = nil
	check("a slow program")
	for _, m := range r.skipped {
		if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlInputScene {
			t.Errorf("a slow program: scene %q", c.Scene)
		}
	}
	known.Store(false)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneUnknown {
		t.Fatalf("scene %+v", sc)
	}
	check("a program that does not answer")
	known.Store(true)
	freshKnown.Store(true)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene %+v", sc)
	}
}

// After the lock screen there is no answer yet about the field: the scene does not become unknown in between
func TestPasswordFieldAfterLock(t *testing.T) {
	var locked atomic.Bool
	locked.Store(true)
	r := newRig(t, func(c *Config) {
		c.ForegroundPoll = 5 * time.Millisecond
		c.InputDesktopSecure = func() (bool, bool) { return locked.Load(), true }
		looked := false
		c.PasswordFocused = func(fresh bool) (bool, bool) { looked = looked || fresh; return false, looked }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneLocked {
		t.Fatalf("scene %+v", sc)
	}
	locked.Store(false)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene %+v", sc)
	}
}

// Other users of the machine can read the event log: going to the lock screen, a UAC prompt or an elevated window and
// back writes nothing there. The messages are what the gateway sends for these switches
func TestSwitchesAreNotLogged(t *testing.T) {
	for _, secure := range []bool{false, true} {
		var logs syncBuffer
		var locked, elevated atomic.Bool
		st := &desktop.State{}
		st.Set(false)
		sender := &refusingSender{}
		r := newRig(t, func(c *Config) {
			c.Log = slog.New(slog.NewTextHandler(&logs, nil)) // as the helper logs without -debug
			c.ForegroundPoll, c.ElevatedPoll = time.Millisecond, time.Millisecond
			c.InputDesktopSecure = func() (bool, bool) { return locked.Load(), true }
			c.ForegroundElevated = func() (bool, bool) { return elevated.Load(), true }
			c.Sender = sender
			if secure {
				c.Secure, c.Desktop, c.Clipboard = true, st, nil
				c.ElevatedFront = c.ForegroundElevated
			}
		})
		r.send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
		r.counts()
		time.Sleep(20 * time.Millisecond)
		before := logs.String()
		for i := range 4 {
			away := i%2 == 0
			locked.Store(away)
			st.Set(away)
			elevated.Store(!away)
			sender.refuse.Store(away)
			time.Sleep(10 * time.Millisecond)
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
			r.send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
			r.send(&ipc.Motion{X: 0.5, Y: 0.5})
			r.send(&ipc.Button{X: 0.5, Y: 0.5, Buttons: 1})
			r.send(&ipc.Key{Code: "ShiftLeft", Down: true})
			r.send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
			r.counts()
		}
		if got := logs.String(); got != before {
			t.Errorf("secure=%v: the switches are logged:\n%s", secure, strings.TrimPrefix(got, before))
		}
	}
}

// The same with keys held down when the lock screen comes, before the helper noticed it: neither input that fails nor
// releasing the keys is logged
func TestSwitchWithKeysHeldIsNotLogged(t *testing.T) {
	var logs syncBuffer
	sender := &refusingSender{}
	r := newRig(t, func(c *Config) {
		c.Log = slog.New(slog.NewTextHandler(&logs, nil))
		c.InputDesktopSecure = func() (bool, bool) { return false, true } // as long as it is not looked at again
		c.PasswordFocused = func(bool) (bool, bool) { return true, true }
		c.Sender = sender
	})
	r.send(&ipc.Control{Kind: ipc.CtrlHostLayout, Layout: ipc.LayoutUS})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.send(&ipc.Key{Code: "MetaLeft", Down: true})
	r.send(&ipc.Key{Code: "KeyL", Down: true})
	r.counts()
	before := logs.String()
	sender.refuse.Store(true)
	r.send(&ipc.Motion{X: 0.5, Y: 0.5})
	r.send(&ipc.Text{Text: "a"})
	r.send(&ipc.Control{Kind: ipc.CtrlReleaseAll})
	r.counts()
	if got := logs.String(); got != before {
		t.Errorf("logged:\n%s", strings.TrimPrefix(got, before))
	}
}

// refusingSender refuses input as the senders do right after the desktop or the window in front changed.
type refusingSender struct {
	fakeSender
	refuse atomic.Bool
}

func (f *refusingSender) Send(ev []input.Event) error {
	if f.refuse.Load() {
		return fmt.Errorf("%w: test", input.ErrNotNow)
	}
	return f.fakeSender.Send(ev)
}

// While an elevated window is in the foreground the user helper sends input_blocked true, and false when it is gone;
// only changes are sent, "cannot tell" counts as not blocked, and nothing is checked outside screen sharing
func TestInputBlocked(t *testing.T) {
	var elevated, known atomic.Bool
	var calls atomic.Int32
	r := newRig(t, func(c *Config) {
		c.ForegroundPoll = 10 * time.Millisecond
		c.ForegroundElevated = func() (bool, bool) { calls.Add(1); return elevated.Load(), known.Load() }
	})
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("checked %d times before screen sharing", n)
	}
	elevated.Store(true) // known is false: cannot tell -> not blocked
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	time.Sleep(50 * time.Millisecond)
	known.Store(true)
	if c := r.expect(ipc.CtrlInputBlocked); !*c.Active {
		t.Fatalf("first input_blocked %+v", c)
	}
	time.Sleep(50 * time.Millisecond) // still elevated: nothing more is sent
	elevated.Store(false)
	if c := r.expect(ipc.CtrlInputBlocked); *c.Active {
		t.Fatalf("second input_blocked %+v", c)
	}
	for _, m := range r.skipped {
		if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlInputBlocked {
			t.Fatalf("input_blocked sent without a change: %+v", c)
		}
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	r.counts() // the stop has been handled
	time.Sleep(30 * time.Millisecond)
	before := calls.Load()
	time.Sleep(60 * time.Millisecond)
	if n := calls.Load(); n != before {
		t.Fatalf("still checking after screen sharing stopped (%d -> %d)", before, n)
	}
	if n := strings.Count(r.logs.String(), "injected input is blocked"); n != 2 {
		t.Fatalf("logged %d times (want one line per change):\n%s", n, r.logs.String())
	}
}

// The secure helper never runs the check (it is only about the normal desktop's UIPI)
func TestInputBlockedNotInSecureHelper(t *testing.T) {
	var calls atomic.Int32
	st := &desktop.State{}
	st.Set(true)
	r := newRig(t, func(c *Config) {
		c.Secure, c.Desktop, c.Clipboard = true, st, nil
		c.ForegroundPoll = 10 * time.Millisecond
		c.ForegroundElevated = func() (bool, bool) { calls.Add(1); return true, true }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	time.Sleep(60 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("the secure helper checked the foreground %d times", n)
	}
}

func TestSecureDesktopHelper(t *testing.T) {
	st := &desktop.State{}
	st.Set(false)
	r := newRig(t, func(c *Config) { c.Secure = true; c.Desktop = st; c.Clipboard = nil })
	if !r.gw.Remote().Has(ipc.CapSecureDesktop) {
		t.Fatal("secure_desktop not declared")
	}
	if d := r.expect(ipc.CtrlDesktop); d.Active == nil || *d.Active {
		t.Fatalf("initial desktop %+v", d)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if tm := r.expect(ipc.CtrlTextMethod); !slices.Equal(tm.Methods, []string{ipc.TextMethodKeyEvent}) {
		t.Fatalf("secure helper offers %v", tm.Methods)
	}
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneLocked {
		t.Fatalf("scene %+v", sc)
	}
	// not the input desktop: nothing is injected
	r.send(&ipc.Text{Text: "abc"})
	r.send(&ipc.Motion{X: 0.5, Y: 0.5})
	r.counts()
	if ev := r.sender.take(); len(ev) != 0 {
		t.Fatalf("injected while the secure desktop is not active: %+v", ev)
	}
	st.Set(true)
	if d := r.expect(ipc.CtrlDesktop); d.Active == nil || !*d.Active {
		t.Fatalf("desktop %+v", d)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodClipboard})
	r.expect(ipc.CtrlTextMethod)
	r.send(&ipc.Text{Text: "Secret1!"})
	r.send(&ipc.Key{Code: "Enter", Down: true})
	r.send(&ipc.Key{Code: "Enter", Down: false})
	c := r.counts()
	if c != (ipc.InputCounts{SecureInputSends: 1}) {
		t.Fatalf("counts on the secure desktop: %+v", c)
	}
	for _, e := range r.sender.take() {
		if e.Flags&input.KeyUnicode != 0 {
			t.Fatal("Unicode key events used on the secure desktop")
		}
	}
	if strings.Contains(r.logs.String(), "Secret") || strings.Contains(r.logs.String(), "KEY") {
		t.Fatalf("secure input logged:\n%s", r.logs.String())
	}
}

// TestSecureHelperElevatedFront checks decision D25: on the normal desktop the secure helper injects only while an
// elevated window is in front, tells the gateway with elevated_front, types committed text as Unicode key events
// there (never on the secure desktop), releases keys it did not press, and logs nothing about it.
func TestSecureHelperElevatedFront(t *testing.T) {
	st := &desktop.State{}
	st.Set(false)
	var elevated atomic.Bool
	r := newRig(t, func(c *Config) {
		c.Secure, c.Desktop, c.Clipboard = true, st, nil
		c.ElevatedPoll = 5 * time.Millisecond
		c.ElevatedFront = func() (bool, bool) { return elevated.Load(), true }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneLocked {
		t.Fatalf("scene before an elevated window %+v", sc)
	}
	r.send(&ipc.Motion{X: 0.5, Y: 0.5})
	r.counts()
	if ev := r.sender.take(); len(ev) != 0 {
		t.Fatalf("injected into the normal desktop without an elevated window: %+v", ev)
	}

	elevated.Store(true)
	if e := r.expect(ipc.CtrlElevatedFront); e.Active == nil || !*e.Active {
		t.Fatalf("elevated_front %+v", e)
	}
	r.send(&ipc.Motion{X: 0.5, Y: 0.5})
	r.send(&ipc.Key{Code: "ShiftLeft", Down: false}) // pressed through the user helper before the window came up
	r.send(&ipc.Text{Text: "管理"})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene with an elevated window %+v", sc)
	}
	c := r.counts()
	if c.TextKeyEvent != 1 || c.SecureInputSends != 0 {
		t.Fatalf("counts with an elevated window: %+v", c)
	}
	var unicode, release, moves int
	for _, e := range r.sender.take() {
		switch {
		case e.Flags&input.KeyUnicode != 0:
			unicode++
		case e.Flags&input.KeyUp != 0:
			release++
		default:
			moves++
		}
	}
	if unicode != 4 || release != 1 || moves != 1 {
		t.Fatalf("injected unicode=%d release=%d other=%d, want 4, 1, 1", unicode, release, moves)
	}

	// the secure desktop comes back (a UAC prompt over the elevated window): never Unicode there
	elevated.Store(false)
	if e := r.expect(ipc.CtrlElevatedFront); e.Active == nil || *e.Active {
		t.Fatalf("elevated_front %+v", e)
	}
	st.Set(true)
	r.expect(ipc.CtrlDesktop)
	r.send(&ipc.Text{Text: "abc"})
	r.counts()
	for _, e := range r.sender.take() {
		if e.Flags&input.KeyUnicode != 0 {
			t.Fatal("Unicode key events used on the secure desktop")
		}
	}
	logs := r.logs.String()
	if strings.Contains(logs, "管理") || strings.Contains(logs, "abc") {
		t.Fatalf("the text was logged:\n%s", logs)
	}
	// one line for the text typed into the elevated window (path and number of characters only), none for the text
	// typed on the secure desktop (its length would be a password's)
	if !strings.Contains(logs, `msg="secure helper committed text" path="unicode key events" seq=2 chars=2 scene=normal`) {
		t.Fatalf("no line for the text sent to the elevated window:\n%s", logs)
	}
	if strings.Count(logs, "secure helper committed text") != 1 || strings.Contains(logs, "chars=3") {
		t.Fatalf("logged text typed on the secure desktop:\n%s", logs)
	}
}

// TestSecureHelperReleasesAfterElevatedLeaves: input that moves the foreground away from an elevated window (Win+R,
// a click on the taskbar) is followed by its releases, which still go out through the secure helper; nothing else does
// (found by the end-to-end check of 2026-12-21: Win stayed down after Win+R from an elevated Notepad).
func TestSecureHelperReleasesAfterElevatedLeaves(t *testing.T) {
	st := &desktop.State{}
	st.Set(false)
	var elevated atomic.Bool
	elevated.Store(true)
	r := newRig(t, func(c *Config) {
		c.Secure, c.Desktop, c.Clipboard = true, st, nil
		c.ElevatedPoll = 5 * time.Millisecond
		c.ElevatedFront = func() (bool, bool) { return elevated.Load(), true }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.expect(ipc.CtrlElevatedFront)
	r.send(&ipc.Key{Code: "MetaLeft", Down: true})
	r.send(&ipc.Button{X: 0.5, Y: 0.9, Buttons: ipc.ButtonLeft | ipc.ButtonRight})
	r.counts()
	r.sender.take()

	elevated.Store(false) // the Run dialog or the taskbar is in front now
	if e := r.expect(ipc.CtrlElevatedFront); e.Active == nil || *e.Active {
		t.Fatalf("elevated_front %+v", e)
	}
	r.send(&ipc.Key{Code: "KeyA", Down: true})                                      // dropped: a press
	r.send(&ipc.Motion{X: 0.1, Y: 0.1})                                             // dropped: not a release
	r.send(&ipc.Button{X: 0.5, Y: 0.9, Buttons: ipc.ButtonLeft | ipc.ButtonMiddle}) // dropped: presses the middle button
	r.send(&ipc.Key{Code: "MetaLeft", Down: false})
	r.send(&ipc.Button{X: 0.5, Y: 0.9, Buttons: ipc.ButtonLeft})
	r.send(&ipc.Button{X: 0.5, Y: 0.9, Buttons: 0})
	r.counts()
	ev := r.sender.take()
	if !input.OnlyReleases(ev) {
		t.Fatalf("injected more than releases after the elevated window left: %+v", ev)
	}
	var keyUps, buttonUps int
	for _, e := range ev {
		switch {
		case !e.Mouse:
			keyUps++
		case e.Flags&(input.MouseLeftUp|input.MouseRightUp) != 0:
			buttonUps++
		}
	}
	if keyUps != 1 || buttonUps != 2 {
		t.Fatalf("key releases %d, button releases %d, want 1 and 2: %+v", keyUps, buttonUps, ev)
	}
	r.send(&ipc.Button{X: 0.1, Y: 0.1, Buttons: 0}) // dropped: no button is down, so it only moves
	r.counts()
	if ev := r.sender.take(); len(ev) != 0 {
		t.Fatalf("a button message that releases nothing moved the pointer: %+v", ev)
	}
}

// TestSecureHelperTextDiagnostics: on the normal desktop the secure helper logs what it did with committed text (the
// path and the number of characters, never the text), also when it drops it because nothing elevated is in front.
func TestSecureHelperTextDiagnostics(t *testing.T) {
	st := &desktop.State{}
	st.Set(false)
	r := newRig(t, func(c *Config) {
		c.Secure, c.Desktop, c.Clipboard = true, st, nil
		c.ElevatedPoll = 5 * time.Millisecond
		c.ElevatedFront = func() (bool, bool) { return false, true }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.expect(ipc.CtrlInputScene)
	r.send(&ipc.Text{Text: "秘密の文"})
	r.counts()
	logs := r.logs.String()
	if !strings.Contains(logs, `path="dropped (no elevated window in front)"`) || !strings.Contains(logs, "chars=4") {
		t.Fatalf("no line for the dropped text:\n%s", logs)
	}
	if strings.Contains(logs, "秘密") {
		t.Fatalf("the text was logged:\n%s", logs)
	}
	if ev := r.sender.take(); len(ev) != 0 {
		t.Fatalf("injected without an elevated window: %+v", ev)
	}
}

func TestElevatedFrontOnlyInSecureHelper(t *testing.T) {
	var calls atomic.Int32
	r := newRig(t, func(c *Config) {
		c.ElevatedPoll = 5 * time.Millisecond
		c.ElevatedFront = func() (bool, bool) { calls.Add(1); return true, true }
	})
	r.counts()
	time.Sleep(30 * time.Millisecond)
	if n := calls.Load(); n != 0 {
		t.Fatalf("the user helper checked for elevated windows %d times", n)
	}
}
