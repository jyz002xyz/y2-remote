package ipc

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// fakeHelper is a helper that accepts a single connection and reports the kinds of CONTROL messages it receives.
func fakeHelper(t *testing.T, path string, caps []string) (<-chan string, func()) {
	t.Helper()
	l, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make(chan string, 16)
	conns := make(chan *proto.Conn, 1)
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
		conns <- c
		for {
			m, err := c.Recv()
			if err != nil {
				close(kinds)
				return
			}
			if ctl, ok := m.(*proto.Control); ok {
				kinds <- ctl.Kind
			}
		}
	}()
	return kinds, func() {
		l.Close()
		select {
		case c := <-conns:
			c.Close()
		default:
		}
	}
}

func next(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case k := <-ch:
		return k
	case <-time.After(3 * time.Second):
		t.Fatal("no CONTROL received")
		return ""
	}
}

func none(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case k, ok := <-ch:
		if ok {
			t.Fatalf("unexpected CONTROL: %s", k)
		}
	case <-time.After(200 * time.Millisecond):
	}
}

func runLink(t *testing.T, path string) (*Link, func()) {
	t.Helper()
	connected := make(chan struct{}, 4)
	l := NewLink(path, Handlers{OnStatus: func(s Status) {
		if s.Connected {
			connected <- struct{}{}
		}
	}}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	return l, func() { cancel(); <-done }
}

func TestCaptureOnDemand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapCaptureOnDemand})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()

	// Even if the wanted state is set before connecting, capture_start arrives once connected
	l.SetCapture(true)
	if k := next(t, kinds); k != proto.CtrlCaptureStart {
		t.Fatalf("got %s", k)
	}
	l.SetCapture(true) // the same state is not sent again
	none(t, kinds)
	l.SetCapture(false)
	if k := next(t, kinds); k != proto.CtrlCaptureStop {
		t.Fatalf("got %s", k)
	}
	l.SetCapture(false)
	none(t, kinds)
	l.SetCapture(true)
	if k := next(t, kinds); k != proto.CtrlCaptureStart {
		t.Fatalf("got %s", k)
	}
}

// The helper sends no_picture and no_lock only to a gateway that says it understands them
func TestDeclaresNoPicture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	l, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, stop := runLink(t, path)
	defer stop()
	nc, err := proto.AcceptChecked(l)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleHelper, Platform: proto.PlatformMock}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Remote().Has(proto.CapNoPicture) || !c.Remote().Has(proto.CapNoLock) {
		t.Fatal("no_picture or no_lock not declared")
	}
}

func TestCaptureNotSentWithoutCapability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapTextInput})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	l.SetCapture(true)
	time.Sleep(300 * time.Millisecond) // wait for the connection
	l.SetCapture(false)
	l.SetCapture(true)
	none(t, kinds)
}

func TestSetCaptureNil(t *testing.T) {
	var l *Link
	l.SetCapture(true) // must not panic
}

// set_text_method is not sent to a helper that does not declare text_method_select
func TestSetTextMethodNeedsCapability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapTextInput})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for !l.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := l.Send(&proto.Control{Kind: proto.CtrlSetTextMethod, Method: proto.TextMethodClipboard}); err != ErrNoTextMethodSelect {
		t.Fatalf("got %v", err)
	}
	none(t, kinds)
}

// A helper that does not declare sound is not asked for it
func TestSetSoundNeedsCapability(t *testing.T) {
	for _, c := range []struct {
		caps []string
		want error
	}{{[]string{proto.CapTextInput}, ErrNoSound}, {[]string{proto.CapSound}, nil}} {
		path := filepath.Join(t.TempDir(), "run", "helper.sock")
		kinds, stopHelper := fakeHelper(t, path, c.caps)
		defer stopHelper()
		l, stop := runLink(t, path)
		defer stop()
		waitConnected(t, l)
		on := true
		if err := l.Send(&proto.Control{Kind: proto.CtrlSetSound, Active: &on}); err != c.want {
			t.Fatalf("%v: got %v", c.caps, err)
		}
		if c.want != nil {
			none(t, kinds)
		} else if k := next(t, kinds); k != proto.CtrlSetSound {
			t.Fatalf("got %s", k)
		}
	}
}

func TestSetTextMethodSent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapTextMethodSelect})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	deadline := time.Now().Add(3 * time.Second)
	for !l.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := l.Send(&proto.Control{Kind: proto.CtrlSetTextMethod, Method: proto.TextMethodClipboard}); err != nil {
		t.Fatal(err)
	}
	if k := next(t, kinds); k != proto.CtrlSetTextMethod {
		t.Fatalf("got %s", k)
	}
}

func waitConnected(t *testing.T, l *Link) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !l.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
}

// Clipboard messages, host_layout and input_counts_request go only to helpers that declared the capability
func TestSendNeedsCapability(t *testing.T) {
	pol := proto.ClipPolicy{ToHost: []string{}, ToClient: []string{}, MaxText: 1, MaxImage: 1, MaxFile: 1, MaxFiles: 1,
		MaxTotal: 1, Rate: proto.MinClipRate}
	msgs := []struct {
		m    proto.Message
		need string
		err  error
	}{
		{&proto.ClipControl{Kind: proto.ClipPolicyKind, Policy: &pol}, proto.CapClipboard, ErrNoClipboard},
		{&proto.ClipData{ID: 1, Data: []byte("x")}, proto.CapClipboard, ErrNoClipboard},
		{&proto.Control{Kind: proto.CtrlHostLayout, Layout: proto.LayoutJP}, proto.CapSecureInput, ErrNoSecureInput},
		{&proto.Control{Kind: proto.CtrlInputCountsRequest}, proto.CapInputCounts, ErrNoInputCounts},
	}
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	_, stopHelper := fakeHelper(t, path, []string{proto.CapTextInput})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)
	for _, c := range msgs {
		if err := l.Send(c.m); err != c.err {
			t.Errorf("%T without %s: %v", c.m, c.need, err)
		}
		if err := capabilityFor(c.m, proto.Hello{Capabilities: []string{c.need}}); err != nil {
			t.Errorf("%T with %s: %v", c.m, c.need, err)
		}
	}
}

// recordingHelper is a helper that accepts a single connection and reports each message it receives as a short
// label: "key", "key_source:<source>" or the CONTROL kind.
func recordingHelper(t *testing.T, path string, caps []string) (<-chan string, func()) {
	t.Helper()
	l, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 64)
	conns := make(chan *proto.Conn, 1)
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
		conns <- c
		for {
			m, err := c.Recv()
			if err != nil {
				close(got)
				return
			}
			switch v := m.(type) {
			case *proto.Key:
				got <- "key"
			case *proto.Control:
				switch v.Kind {
				case proto.CtrlKeySource:
					got <- "key_source:" + v.Source
				case proto.CtrlSetScreen:
					got <- fmt.Sprintf("screen:%dx%d", v.Width, v.Height)
				default:
					got <- v.Kind
				}
			}
		}
	}()
	return got, func() {
		l.Close()
		select {
		case c := <-conns:
			c.Close()
		default:
		}
	}
}

// expectSeq reads len(want) labels from ch and compares them in order, then checks nothing else arrives.
func expectSeq(t *testing.T, ch <-chan string, want ...string) {
	t.Helper()
	for i, w := range want {
		if g := next(t, ch); g != w {
			t.Fatalf("message %d: got %s, want %s", i, g, w)
		}
	}
	none(t, ch)
}

// A KEY whose source differs from the last one sent is preceded by key_source; repeats are not sent again
func TestSendKeySource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	got, stopHelper := recordingHelper(t, path, []string{proto.CapInputCounts, proto.CapCaptureOnDemand})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)
	key := &proto.Key{Seq: proto.Seq{N: 1}, Code: "KeyA", Down: true}

	// A new connection starts at direct: the first direct key needs no key_source
	for _, src := range []string{proto.KeySourceDirect, proto.KeySourceKeyField, proto.KeySourceKeyField,
		proto.KeySourceDirect, proto.KeySourceDirect} {
		if err := l.SendKey(key, src); err != nil {
			t.Fatal(err)
		}
	}
	expectSeq(t, got, "key", "key_source:keyfield", "key", "key", "key_source:direct", "key", "key")

	// capture_start resets the source to direct on both sides
	if err := l.SendKey(key, proto.KeySourceKeyField); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, got, "key_source:keyfield", "key")
	l.SetCapture(true)
	expectSeq(t, got, proto.CtrlCaptureStart)
	if err := l.SendKey(key, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	if err := l.SendKey(key, proto.KeySourceKeyField); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, got, "key", "key_source:keyfield", "key")
}

// A helper without input_counts never gets key_source, and Send refuses it
func TestSendKeySourceNeedsInputCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	got, stopHelper := recordingHelper(t, path, []string{proto.CapTextInput})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)
	key := &proto.Key{Seq: proto.Seq{N: 1}, Code: "KeyA", Down: true}
	for _, src := range []string{proto.KeySourceKeyField, proto.KeySourceDirect, proto.KeySourceKeyField} {
		if err := l.SendKey(key, src); err != nil {
			t.Fatal(err)
		}
	}
	expectSeq(t, got, "key", "key", "key")
	if err := l.Send(&proto.Control{Kind: proto.CtrlKeySource, Source: proto.KeySourceKeyField}); err != ErrNoInputCounts {
		t.Fatalf("got %v", err)
	}
}

// The source resets to direct when the helper reconnects
func TestSendKeySourceResetOnReconnect(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	got, stopHelper := recordingHelper(t, path, []string{proto.CapInputCounts})
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)
	key := &proto.Key{Seq: proto.Seq{N: 1}, Code: "KeyA", Down: true}
	if err := l.SendKey(key, proto.KeySourceKeyField); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, got, "key_source:keyfield", "key")
	stopHelper()
	deadline := time.Now().Add(3 * time.Second)
	for l.Status().Connected && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	got2, stopHelper2 := recordingHelper(t, path, []string{proto.CapInputCounts})
	defer stopHelper2()
	waitConnected(t, l)
	if err := l.SendKey(key, proto.KeySourceKeyField); err != nil {
		t.Fatal(err)
	}
	if err := l.SendKey(key, proto.KeySourceDirect); err != nil {
		t.Fatal(err)
	}
	expectSeq(t, got2, "key_source:keyfield", "key", "key_source:direct", "key")
}

// A helper that floods the gateway with CONTROL messages is disconnected
func TestControlFloodDisconnects(t *testing.T) {
	t.Parallel()
	for name, m := range map[string]proto.Message{
		"control": &proto.Control{Kind: proto.CtrlTextUndelivered},
		"clip":    &proto.ClipControl{Kind: proto.ClipAvailable},
		"cursor shape": &proto.CursorShape{ID: 1, Width: 1, Height: 1, DispW: 0.1, DispH: 0.1,
			PNG: []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")},
		"cursor state": &proto.CursorState{Visible: true, ID: 1, X: 0.5, Y: 0.5},
	} {
		t.Run(name, func(t *testing.T) { testFlood(t, m) })
	}
}

func testFlood(t *testing.T, m proto.Message) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	ln, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Parallel() // only now: Listen changes the umask of the whole process for a moment, which directories made meanwhile get
	sent := make(chan int, 1)
	go func() {
		nc, err := proto.AcceptChecked(ln)
		if err != nil {
			return
		}
		defer nc.Close()
		c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleHelper, Platform: proto.PlatformMock,
			Capabilities: []string{proto.CapClipboard}}, 3*time.Second)
		if err != nil {
			return
		}
		n := 0
		for ; n < 100*controlBurst; n++ {
			if c.Send(m) != nil {
				break
			}
		}
		sent <- n
	}()
	received := 0
	l := NewLink(path, Handlers{OnControl: func(*proto.Control) { received++ }, OnClipControl: func(*proto.ClipControl) { received++ },
		OnCursorShape: func(*proto.CursorShape) { received++ }, OnCursorState: func(*proto.CursorState) { received++ }},
		slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	select {
	case n := <-sent:
		if n == 100*controlBurst {
			t.Error("the helper was not disconnected")
		}
	case <-time.After(20 * time.Second):
		t.Error("the helper is still sending")
	}
	cancel()
	<-done
	if received < controlBurst {
		t.Errorf("only %d messages got through", received)
	}
}

// After AskAgain the next SetCapture(true) sends capture_start again; nothing is sent by itself
func TestAskAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapCaptureOnDemand, proto.CapCaptureRecreate})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	l.SetCapture(true)
	if k := next(t, kinds); k != proto.CtrlCaptureStart {
		t.Fatalf("got %s", k)
	}
	l.AskAgain()
	none(t, kinds)
	l.SetCapture(true) // a new client connection while the old one is still counted
	if k := next(t, kinds); k != proto.CtrlCaptureStart {
		t.Fatalf("got %s", k)
	}
	l.SetCapture(true)
	none(t, kinds)
	l.AskAgain()
	l.SetCapture(false) // the helper may be capturing: it is told to stop all the same
	if k := next(t, kinds); k != proto.CtrlCaptureStop {
		t.Fatalf("got %s", k)
	}
	l.AskAgain()
	l.SetCapture(false) // it was told already
	none(t, kinds)
	var nl *Link
	nl.AskAgain() // must not panic
}
