package helper

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// What waits behind a long text when the button is pressed is handled as after the stop, whichever Serve takes first:
// repeated, because it is chance which one that is.
func TestStopWhileMessagesWait(t *testing.T) {
	for _, tc := range []struct {
		name string
		next func() ipc.Message
	}{
		{"input", func() ipc.Message { return &ipc.Key{Code: "KeyQ", Down: true} }},
		{"capture_stop", func() ipc.Message { return &ipc.Control{Kind: ipc.CtrlCaptureStop} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 12 {
				sg := &signs{}
				r := signRig(t, sg, func(c *Config) { c.UnicodePace = 5 * time.Millisecond })
				r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
				r.counts()
				r.send(&ipc.Text{Text: longText})
				go func() { _ = r.gw.Send(tc.next()) }() // taken once the text ends
				time.Sleep(20 * time.Millisecond)
				r.sender.take()
				sg.last().press()
				if c := r.expect(ipc.CtrlCaptureClosed); c.Reason != ipc.CaptureClosedExternal {
					t.Fatalf("reason %q", c.Reason)
				}
				for _, e := range r.sender.take() {
					if e.Flags&input.KeyUnicode == 0 && e.Flags&input.KeyUp == 0 {
						t.Fatalf("a key was pressed after the stop: %+v", e)
					}
				}
			}
		})
	}
}

// Typing into a field that cannot be told apart from one for passwords ends too.
func TestStopWhileTypingUnsure(t *testing.T) {
	sg := &signs{}
	r := signRig(t, sg, func(c *Config) {
		c.UnicodePace = 20 * time.Millisecond
		c.PasswordFocused = func(bool) (bool, bool) { return false, false }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	r.send(&ipc.Text{Text: longText})
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	sg.last().press()
	r.expect(ipc.CtrlCaptureClosed)
	if d := time.Since(start); d > time.Second {
		t.Fatalf("stopped after %v", d)
	}
}

// A stop that the gateway could not be told about, because the connection ended, is told at the next capture_start.
func TestStopAsTheConnectionEnds(t *testing.T) {
	for name, pressFirst := range map[string]bool{"stopped after": false, "stopped before": true} {
		t.Run(name, func(t *testing.T) {
			sg := &signs{}
			enc := &slowEncoder{end: make(chan struct{})}
			r := signRig(t, sg, func(c *Config) { c.NewEncoder = enc.create })
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
			r.counts()
			steps := []func(){func() { r.gw.Close() }, sg.last().press}
			if pressFirst {
				steps[0], steps[1] = steps[1], steps[0]
			}
			steps[0]()
			time.Sleep(50 * time.Millisecond) // the period is ending, and the sign is still there
			steps[1]()
			close(enc.end)
			<-r.done
			r.reconnect()
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
			r.expect(ipc.CtrlCaptureClosed)
			if sg.count() != 1 {
				t.Fatal("shared again")
			}
			r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart}) // somebody asked for it
			r.counts()
			if sg.count() != 2 {
				t.Fatal("not shared again")
			}
		})
	}
}

// The third stop could not be told, and the limit is over when the gateway asks again: it is told as one stop, not as
// "repeated", which would make the gateway start a limit of its own.
func TestUntoldStopAfterTheLimit(t *testing.T) {
	sg := &signs{}
	enc := &slowEncoder{end: make(chan struct{})}
	r := signRig(t, sg, func(c *Config) { c.NewEncoder = enc.create })
	for range externalCloseLimit - 1 {
		r.h.recordExternalClose()
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	r.gw.Close()
	time.Sleep(50 * time.Millisecond)
	sg.last().press()
	close(enc.end)
	<-r.done
	if !r.h.recreateBlocked() {
		t.Fatal("the stop was not counted")
	}
	r.h.now = func() time.Time { return time.Now().Add(time.Hour) }
	r.reconnect()
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if c := r.expect(ipc.CtrlCaptureClosed); c.Reason != ipc.CaptureClosedExternal {
		t.Fatalf("reason %q", c.Reason)
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	if sg.count() != 2 {
		t.Fatal("not shared again")
	}
}

// A refusal within the limit is neither counted nor kept when it cannot be sent: after the limit, sharing starts.
func TestRefusalIsNoStop(t *testing.T) {
	sg := &signs{}
	r := signRig(t, sg, nil)
	for range externalCloseLimit {
		r.h.recordExternalClose()
	}
	until, closes := r.h.until, len(r.h.closes)
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if c := r.expect(ipc.CtrlCaptureClosed); c.Reason != ipc.CaptureClosedRepeated {
		t.Fatalf("reason %q", c.Reason)
	}
	r.cancel()
	<-r.done
	if r.h.until != until || len(r.h.closes) != closes {
		t.Fatal("the refusal was counted")
	}
	s := &session{h: r.h, c: r.gw, log: r.h.cfg.Log} // a connection that is gone
	r.gw.Close()
	s.refuseStart()
	if r.h.owed {
		t.Fatal("a refusal that could not be sent was kept as a stop")
	}
	r.h.now = func() time.Time { return time.Now().Add(time.Hour) }
	r.reconnect()
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	if sg.count() != 1 {
		t.Fatal("not shared after the limit")
	}
}

// What a device copies does not reach the host's clipboard after the stop.
// Repeated like TestStopWhileMessagesWait.
func TestStopEndsClipboardFromDevice(t *testing.T) {
	for range 16 {
		sg := &signs{}
		share := &fakeShare{}
		r := signRig(t, sg, func(c *Config) { c.ClipShare = share; c.UnicodePace = 5 * time.Millisecond })
		text := []byte("from the device")
		r.send(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: clipPolicy()})
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: int64(len(text))}}})
		r.expectClip(ipc.ClipAccept)
		r.send(&ipc.ClipData{ID: 1, Item: 0, Offset: 0, Data: text})
		r.send(&ipc.Text{Text: longText})
		go func() { _ = r.gw.Send(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1}) }() // taken once the text ends
		time.Sleep(20 * time.Millisecond)
		sg.last().press()
		r.expect(ipc.CtrlCaptureClosed)
		share.mu.Lock()
		set := len(share.set)
		share.mu.Unlock()
		if set != 0 {
			t.Fatal("the host clipboard was set after the stop")
		}
	}
}

// While the desktops switch back and forth, the wait starts again with every switch, for the cursor too.
func TestSecureGateWaitsAfterEverySwitch(t *testing.T) {
	const settle = 200 * time.Millisecond
	var secure atomic.Bool
	fresh := make(chan struct{}, 4)
	g := newSecureGate(secure.Load, settle, func() { fresh <- struct{}{} })
	closed := func(when string) {
		t.Helper()
		if g.video(true) || g.cursor() {
			t.Fatalf("open %s", when)
		}
	}
	closed("at the start")
	secure.Store(true)
	closed("right after the first switch")
	time.Sleep(settle / 2)
	secure.Store(false)
	closed("on the user's desktop")
	secure.Store(true)
	closed("right after the second switch")
	time.Sleep(settle * 3 / 4) // the first wait would be over by now
	closed("before the wait is over")
	select {
	case <-fresh:
	case <-time.After(5 * time.Second):
		t.Fatal("no new picture was asked for")
	}
	if g.video(false) || !g.cursor() || !g.video(true) || !g.video(false) {
		t.Fatal("does not open with the next keyframe")
	}
	if len(fresh) != 0 {
		t.Fatal("asked twice")
	}
}

// slowEncoder goes on sending frames after its context ended, until end is closed (y2-wincap that hangs).
type slowEncoder struct {
	fakeEncoder
	end      chan struct{}
	canceled atomic.Bool
}

func (e *slowEncoder) create(func(cursor.Event)) Encoder {
	e.keyframes, e.refreshes = &atomic.Int32{}, &atomic.Int32{}
	return e
}

func (e *slowEncoder) Run(ctx context.Context, out func(video.Frame) error) error {
	for {
		select {
		case <-e.end:
			return nil
		case <-ctx.Done():
			e.canceled.Store(true)
		default:
		}
		if err := out(video.Frame{Data: []byte{0, 0, 0, 1, 0x65, 0x88}, Keyframe: true, PTSMicro: 1}); err != nil {
			<-e.end
			return nil
		}
		time.Sleep(time.Millisecond)
	}
}

// The button ends the pictures and the clipboard at once, also while y2-wincap takes long to end.
func TestStopIsImmediate(t *testing.T) {
	sg := &signs{}
	share := &fakeShare{}
	enc := &slowEncoder{end: make(chan struct{})}
	r := signRig(t, sg, func(c *Config) { c.ClipShare, c.NewEncoder = share, enc.create })
	r.send(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: clipPolicy()})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()
	share.copyOnHost("copied before the stop")
	r.expectClip(ipc.ClipAvailable)
	sg.last().press()
	time.Sleep(100 * time.Millisecond) // what was on its way
	for more := true; more; {
		select {
		case <-r.msgs:
		default:
			more = false
		}
	}
	if !enc.canceled.Load() {
		t.Fatal("the capture was not ended at once")
	}
	share.copyOnHost("copied after the stop")
	select {
	case m := <-r.msgs:
		t.Fatalf("sent after the stop: %+v", m)
	case <-time.After(150 * time.Millisecond):
	}
	if sg.last().closed.Load() {
		t.Fatal("the sign went before the capture ended")
	}
	close(enc.end)
	r.expect(ipc.CtrlCaptureClosed)
}

// gateRig is a secure helper whose y2-wincap sends keyframes and other frames in turn.
type gateEncoder struct {
	onMeta func(cursor.Event)
	asked  atomic.Int32 // keyframes asked for
	runs   atomic.Int32 // captures that have begun
	turn   atomic.Int32 // the test's count of switches: pictures, shapes and positions carry the value from before they are handed over
}

func (e *gateEncoder) Run(ctx context.Context, out func(video.Frame) error) error {
	e.onMeta(cursor.Monitor{Width: 1280, Height: 720})
	e.onMeta(cursor.Format{Width: 1280, Height: 720})
	e.runs.Add(1)
	for i := 0; ctx.Err() == nil; i++ {
		turn := e.turn.Load()
		shape := 11 + uint32(turn)
		if err := out(video.Frame{Data: []byte{0, 0, 0, 1, 0x65, byte(e.asked.Load()), byte(turn)}, Keyframe: i%4 == 0, PTSMicro: 1}); err != nil {
			return err
		}
		e.onMeta(cursor.Shape{ID: shape, Width: 4, Height: 4, RGBA: []byte(strings.Repeat("x", 64))})
		e.onMeta(cursor.State{Visible: true, ShapeID: shape, X: 320 + 640*int(turn), Y: 360}) // x = 0.25, and 0.75 after the switch
		time.Sleep(2 * time.Millisecond)
	}
	return nil
}
func (e *gateEncoder) RequestKeyframe() { e.asked.Add(1) }
func (e *gateEncoder) ResendCursor()    {}
func (e *gateEncoder) Refresh()         {}

// The secure helper sends pictures and the cursor only while the secure desktop is the input desktop, whatever the
// gateway asks for: there is no sign for what it captures.
func TestSecureHelperSendsOnlySecureDesktop(t *testing.T) {
	var secure atomic.Bool
	st := &desktop.State{}
	st.Set(false)
	enc := &gateEncoder{}
	r := newRig(t, func(c *Config) {
		c.Secure, c.Desktop, c.DesktopNow, c.Clipboard = true, st, secure.Load, nil
		c.NewEncoder = func(on func(cursor.Event)) Encoder { enc.onMeta = on; return enc }
	})
	// pictures and cursor messages that arrive within d
	seen := func(d time.Duration) (frames []*ipc.VideoFrame, cursors int) {
		t.Helper()
		for end := time.After(d); ; {
			select {
			case m := <-r.msgs:
				switch v := m.(type) {
				case *ipc.VideoFrame:
					frames = append(frames, v)
				case *ipc.CursorShape, *ipc.CursorState:
					cursors++
				}
			case <-end:
				return frames, cursors
			}
		}
	}
	for range 3 {
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		if f, c := seen(60 * time.Millisecond); len(f) != 0 || c != 0 {
			t.Fatalf("%d pictures and %d cursor messages of the user's desktop", len(f), c)
		}
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	}
	runs := enc.runs.Load()
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	for end := time.Now().Add(10 * time.Second); enc.runs.Load() == runs; {
		if time.Now().After(end) {
			t.Fatal("the capture did not start")
		}
		seen(5 * time.Millisecond)
	}

	// The next picture, however long a busy machine takes
	next := func(what string) *ipc.VideoFrame {
		t.Helper()
		for end := time.After(10 * time.Second); ; {
			select {
			case m := <-r.msgs:
				if f, ok := m.(*ipc.VideoFrame); ok {
					return f
				}
			case <-end:
				t.Fatalf("no picture of %s", what)
			}
		}
	}

	// a UAC prompt comes up: first a new keyframe, and nothing captured before it
	asked := enc.asked.Load()
	switched := time.Now()
	secure.Store(true)
	f := next("the secure desktop")
	if d := time.Since(switched); d < gateSettle {
		t.Fatalf("a picture %v after the switch", d)
	}
	if !f.Keyframe || int32(f.Data[5]) != asked+1 {
		t.Fatalf("the first picture: keyframe %v, after %d requests (want %d)", f.Keyframe, f.Data[5], asked+1)
	}
	if f, c := seen(gateSettle); len(f) == 0 || c == 0 {
		t.Fatalf("%d pictures and %d cursor messages of the secure desktop", len(f), c)
	}

	// and goes away. What was let out before the switch can still arrive; what was handed over after it must not
	secure.Store(false)
	turn := enc.turn.Add(1)
	for end := time.After(150 * time.Millisecond); end != nil; {
		select {
		case m := <-r.msgs:
			switch v := m.(type) {
			case *ipc.VideoFrame:
				if int32(v.Data[6]) == turn {
					t.Fatal("a picture from after the switch back")
				}
			case *ipc.CursorShape:
				if v.ID == 11+uint32(turn) {
					t.Fatal("a cursor shape from after the switch back")
				}
			case *ipc.CursorState:
				if v.X > 0.5 {
					t.Fatal("a cursor position from after the switch back")
				}
			}
		case <-end:
			end = nil
		}
	}
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})

	// started on the lock screen: at once
	asked = enc.asked.Load()
	secure.Store(true)
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	// (at once: the picture was not asked for, as it is after the time the gate waits)
	if f := next("the lock screen"); !f.Keyframe || int32(f.Data[5]) != asked {
		t.Fatalf("the first picture of the lock screen: keyframe %v, after %d requests (want %d)", f.Keyframe, f.Data[5], asked)
	}
}
