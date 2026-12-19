package ipc

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// fakeHelper は 1 接続だけ受け付け、受け取った CONTROL の種別を返すヘルパー。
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
		t.Fatal("CONTROL が届きません")
		return ""
	}
}

func none(t *testing.T, ch <-chan string) {
	t.Helper()
	select {
	case k, ok := <-ch:
		if ok {
			t.Fatalf("余分な CONTROL: %s", k)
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

	// 接続前に希望を設定しても、接続した時点で capture_start が届く
	l.SetCapture(true)
	if k := next(t, kinds); k != proto.CtrlCaptureStart {
		t.Fatalf("got %s", k)
	}
	l.SetCapture(true) // 同じ状態は送らない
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

func TestCaptureNotSentWithoutCapability(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	kinds, stopHelper := fakeHelper(t, path, []string{proto.CapTextInput})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	l.SetCapture(true)
	time.Sleep(300 * time.Millisecond) // 接続を待つ
	l.SetCapture(false)
	l.SetCapture(true)
	none(t, kinds)
}

func TestSetCaptureNil(t *testing.T) {
	var l *Link
	l.SetCapture(true) // パニックしない
}

// text_method_select を宣言しないヘルパーには set_text_method を送らない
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
