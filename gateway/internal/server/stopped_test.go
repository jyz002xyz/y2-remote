package server

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

var stopCaps = []string{ipc.CapCaptureOnDemand, ipc.CapCaptureRecreate}

// stoppedServer is a server whose client was sharing the screen when it was stopped on the host.
func stoppedServer(t *testing.T) (s *Server, h *testHelper, dial func(query string) *websocket.Conn) {
	t.Helper()
	s = newTestServer(t, base())
	h = withHelper(t, s, stopCaps)
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	dial = func(query string) *websocket.Conn {
		ws := dialWSQuery(t, srv.URL, query, c)
		t.Cleanup(func() { ws.CloseNow() })
		return ws
	}
	dial("")
	if h.nextControl(t, ipc.CtrlCaptureStart, 3*time.Second) == nil {
		t.Fatal("no capture_start for the first client")
	}
	h.send(t, &ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
	if h.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
		t.Fatal("capture_start right after capture_closed")
	}
	return s, h, dial
}

// Screen sharing stopped on the host stays stopped when the helper restarts while the client's page is still open
func TestStoppedStaysOverHelperRestart(t *testing.T) {
	_, h, _ := stoppedServer(t)
	h.stop()
	h2 := startTestHelper(t, h.path, stopCaps)
	if h2.nextControl(t, ipc.CtrlCaptureStart, 4*time.Second) != nil {
		t.Fatal("capture_start after the helper restarted, although nobody asked for it")
	}
}

// ... and when another page or device connects, or a page connects again by itself
func TestStoppedStaysOverNewConnection(t *testing.T) {
	_, h, dial := stoppedServer(t)
	dial("")
	if h.nextControl(t, ipc.CtrlCaptureStart, time.Second) != nil {
		t.Fatal("capture_start for a connection that did not ask to resume")
	}
}

// "Reconnect" (/ws?resume=1) starts it again, also after a helper restart; later connections then share as usual
func TestStoppedResumes(t *testing.T) {
	s, h, dial := stoppedServer(t)
	h.stop()
	h2 := startTestHelper(t, h.path, stopCaps)
	up := func() bool {
		h2.mu.Lock()
		defer h2.mu.Unlock()
		return h2.conn != nil
	}
	for deadline := time.Now().Add(4 * time.Second); !up(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the second helper did not connect")
		}
	}
	if h2.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
		t.Fatal("capture_start before resume")
	}
	// A device that was not told that sharing was stopped only connects
	dial("?resume=1")
	if h2.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
		t.Fatal("capture_start for a client that did not know that sharing was stopped")
	}
	s.mu.Lock()
	sid := s.cur.sid
	s.mu.Unlock()
	// ... and so does one that was sent the message but did not get it, like a phone that is asleep
	told := ""
	var arrived func()
	s.tellStopped(sid, s.stoppedReason(), func(v any, f func()) {
		told, _ = v.(map[string]any)["reason"].(string)
		arrived = f
	})
	if told != ipc.CaptureClosedExternal {
		t.Fatalf("told %q", told)
	}
	dial("?resume=1")
	if h2.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
		t.Fatal("capture_start for a client that the message did not reach")
	}
	arrived()
	dial("?resume=1")
	if h2.nextControl(t, ipc.CtrlCaptureStart, 3*time.Second) == nil {
		t.Fatal("no capture_start after resume")
	}
	if r := s.stoppedReason(); r != "" {
		t.Fatalf("still stopped (%s)", r)
	}
}

// The client connects again while the message that sharing was stopped is on its way: the helper takes the capture_start
// after it stopped, so it has to be told to stop again. "Reconnect" still starts it, as after any other stop
func TestStoppedWhileReconnecting(t *testing.T) {
	s := newTestServer(t, base())
	h := withHelper(t, s, stopCaps)
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	dial := func(query string) *websocket.Conn {
		ws := dialWSQuery(t, srv.URL, query, c)
		t.Cleanup(func() { ws.CloseNow() })
		return ws
	}
	next := func(kind string) {
		t.Helper()
		if h.nextControl(t, kind, 3*time.Second) == nil {
			t.Fatalf("no %s", kind)
		}
	}
	ws := dial("")
	next(ipc.CtrlCaptureStart)
	ws.CloseNow()
	next(ipc.CtrlCaptureStop)
	dial("")
	next(ipc.CtrlCaptureStart)
	h.send(t, &ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
	next(ipc.CtrlCaptureStop)
	if h.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
		t.Fatal("started again")
	}
	s.mu.Lock()
	sid := s.cur.sid
	s.mu.Unlock()
	s.tellStopped(sid, s.stoppedReason(), func(_ any, arrived func()) { arrived() })
	dial("?resume=1")
	next(ipc.CtrlCaptureStart)
}

// "Reconnect" on a client that was not told does not undo a stop that comes while it is handled
func TestStoppedWhileResuming(t *testing.T) {
	s := newTestServer(t, base())
	s.stoppedMu.Lock() // as setStopped has it
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.resume(&session{sid: "not told", log: s.log})
	}()
	time.Sleep(50 * time.Millisecond) // until resume waits for stoppedMu
	s.setStoppedLocked(ipc.CaptureClosedExternal)
	s.stoppedMu.Unlock()
	<-done
	if s.stoppedReason() == "" {
		t.Fatal("no longer stopped")
	}
}

// No video reaches the clients while stopped, whatever the helper sends (a helper without capture_on_demand)
func TestStoppedDropsVideo(t *testing.T) {
	s, _, _ := stoppedServer(t)
	s.engine.Store(nil)
	s.onHelperVideo(&ipc.VideoFrame{Keyframe: true, Data: []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f}})
	if s.plid != "" {
		t.Fatal("the frame was used")
	}
}

// The stopped state outlives the gateway, and "Reconnect" ends it for the next start too
func TestStoppedStaysOverGatewayRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	start := func() *Server {
		s := newTestServer(t, base())
		a, err := audit.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { a.Close() })
		s.audit = a
		s.loadStopped()
		return s
	}
	s := start()
	if r := s.stoppedReason(); r != "" {
		t.Fatalf("stopped at the first start (%s)", r)
	}
	s.setStopped(ipc.CaptureClosedRepeated)
	s.setStopped(ipc.CaptureClosedExternal)
	s = start()
	if r := s.stoppedReason(); r != ipc.CaptureClosedExternal {
		t.Fatalf("after a restart: %q", r)
	}
	s.tellStopped("", s.stoppedReason(), func(_ any, arrived func()) { arrived() })
	s.resume(&session{log: s.log})
	if r := start().stoppedReason(); r != "" {
		t.Fatalf("after resume and a restart: %q", r)
	}
}

// While the state cannot be written, the gateway keeps trying
func TestStoppedFileIsRetried(t *testing.T) {
	defer func(d time.Duration) { stoppedRetry = d }(stoppedRetry)
	stoppedRetry = 20 * time.Millisecond
	s := newTestServer(t, base())
	a, err := audit.Open(filepath.Join(t.TempDir(), "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	s.audit = a
	p := s.stoppedPath()
	if err := os.Mkdir(p, 0o700); err != nil { // in the way
		t.Fatal(err)
	}
	s.setStopped(ipc.CaptureClosedExternal)
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the file was not written later")
		}
	}
}

// "Reconnect" when no picture ever came asks the helper again even if it replaces a connection (its start may have
// failed); with a picture nothing is sent twice
func TestResumeWithoutPictureAsksAgain(t *testing.T) {
	for _, picture := range []bool{false, true} {
		s := newTestServer(t, base())
		h := withHelper(t, s, stopCaps)
		c := login(t, s)
		srv := httptest.NewServer(s.Handler())
		ws1 := dialWS(t, srv.URL, c)
		if h.nextControl(t, ipc.CtrlCaptureStart, 3*time.Second) == nil {
			t.Fatal("no capture_start")
		}
		if picture {
			s.mu.Lock()
			s.plid = "42e01f"
			s.mu.Unlock()
		}
		ws2 := dialWSQuery(t, srv.URL, "?resume=1", c)
		if got := h.nextControl(t, ipc.CtrlCaptureStart, time.Second); (got == nil) != picture {
			t.Fatalf("picture=%v: capture_start again: %v", picture, got != nil)
		}
		ws1.CloseNow()
		ws2.CloseNow()
		srv.Close()
	}
}
