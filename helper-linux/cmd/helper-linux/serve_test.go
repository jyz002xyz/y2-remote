package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/scene"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeOpener opens fake sessions and remembers them.
type fakeOpener struct {
	mu       sync.Mutex
	sessions []*fakeSession
	err      error // Open fails with it
}

func (o *fakeOpener) Name() string { return "fake" }
func (o *fakeOpener) Open(context.Context) (backend.Session, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return nil, o.err
	}
	s := &fakeSession{done: make(chan struct{})}
	o.sessions = append(o.sessions, s)
	return s, nil
}
func (o *fakeOpener) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.sessions)
}
func (o *fakeOpener) last() *fakeSession {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sessions[len(o.sessions)-1]
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type serveEnv struct {
	t      *testing.T
	h      *helper
	opener *fakeOpener
	gw     *ipc.Conn
	ctls   chan *ipc.Control
	logs   *syncBuffer
	clock  time.Time
	cmu    sync.Mutex
	done   chan struct{}
}

func newServeEnv(t *testing.T) *serveEnv {
	e := &serveEnv{t: t, opener: &fakeOpener{}, ctls: make(chan *ipc.Control, 100), logs: &syncBuffer{},
		clock: time.Unix(1_000_000, 0), done: make(chan struct{})}
	h := newTestHelper(t, "clipboard", nil, nil)
	h.log = slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	h.opener = e.opener
	h.enc = &video.Encoder{}
	h.runVideo = func(ctx context.Context, _ backend.Stream, _ func(video.Info), _ func(video.Frame) error) error {
		<-ctx.Done()
		return nil
	}
	h.scrollPref = func() (bool, error) { return true, nil }
	h.readLayout = func(string) (string, error) { return "[('xkb', 'jp')]", nil }
	h.openLock = func() scene.LockSource { return &fakeLock{l: scene.Unlocked} }
	h.downloadDir = t.TempDir()
	h.now = func() time.Time { e.cmu.Lock(); defer e.cmu.Unlock(); return e.clock }
	e.h = h

	hc, gc := net.Pipe()
	go func() {
		defer close(e.done)
		h.serve(context.Background(), hc)
	}()
	gw, err := ipc.Handshake(gc, ipc.Hello{Role: ipc.RoleGateway}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	e.gw = gw
	go func() {
		for {
			m, err := gw.Recv()
			if err != nil {
				close(e.ctls)
				return
			}
			if c, ok := m.(*ipc.Control); ok {
				e.ctls <- c
			}
		}
	}()
	t.Cleanup(func() {
		gw.Close()
		select {
		case <-e.done:
		case <-time.After(5 * time.Second):
			t.Error("serve did not end after the gateway disconnected")
		}
	})
	return e
}

func (e *serveEnv) advance(d time.Duration) {
	e.cmu.Lock()
	e.clock = e.clock.Add(d)
	e.cmu.Unlock()
}

func (e *serveEnv) send(kind string) {
	e.t.Helper()
	if err := e.gw.Send(&ipc.Control{Kind: kind}); err != nil {
		e.t.Fatal(err)
	}
}

// waitFor waits for a CONTROL of kind (others are skipped) and returns it.
func (e *serveEnv) waitFor(kind string) *ipc.Control {
	e.t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case c, ok := <-e.ctls:
			if !ok {
				e.t.Fatalf("connection closed while waiting for %s", kind)
			}
			if c.Kind == kind {
				return c
			}
		case <-timeout:
			e.t.Fatalf("no %s", kind)
		}
	}
}

// start sends capture_start and waits until the new session's scene was reported.
func (e *serveEnv) start() {
	e.t.Helper()
	e.send(ipc.CtrlCaptureStart)
	if c := e.waitFor(ipc.CtrlInputScene); c.Scene != ipc.SceneNormal {
		e.t.Fatalf("scene %s", c.Scene)
	}
}

// closeOutside simulates Mutter closing the session (the stop button in the top bar) and returns capture_closed.
func (e *serveEnv) closeOutside() string {
	e.t.Helper()
	s := e.opener.last()
	close(s.done)
	r := e.waitFor(ipc.CtrlCaptureClosed).Reason
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if !closed {
		e.t.Fatal("the session closed from outside was not cleaned up")
	}
	return r
}

func TestHelloCapabilities(t *testing.T) {
	e := newServeEnv(t)
	r := e.gw.Remote()
	for _, c := range []string{ipc.CapClipboard, ipc.CapSecureInput, ipc.CapInputCounts, ipc.CapCaptureRecreate, ipc.CapCaptureOnDemand} {
		if !r.Has(c) {
			t.Errorf("capability %s not declared", c)
		}
	}
	if r.HostLayout != ipc.LayoutJP {
		t.Errorf("host layout %q", r.HostLayout)
	}
}

// A session closed from outside ends only that screen sharing period; the next capture_start creates a new session.
// After externalCloseLimit closes within externalCloseWindow, capture_start is refused until the window has passed.
func TestClosedOutsideRecreates(t *testing.T) {
	e := newServeEnv(t)
	e.start()
	if r := e.closeOutside(); r != ipc.CaptureClosedExternal {
		t.Fatalf("reason %s", r)
	}
	e.advance(time.Minute)
	e.start()
	if e.opener.count() != 2 {
		t.Fatalf("sessions %d", e.opener.count())
	}
	if r := e.closeOutside(); r != ipc.CaptureClosedExternal {
		t.Fatalf("reason %s", r)
	}
	e.advance(time.Minute)
	e.start()
	if r := e.closeOutside(); r != ipc.CaptureClosedRepeated {
		t.Fatalf("third close within the window: %s", r)
	}
	// Refused while the window lasts
	e.advance(externalCloseWindow - time.Second)
	e.send(ipc.CtrlCaptureStart)
	if r := e.waitFor(ipc.CtrlCaptureClosed).Reason; r != ipc.CaptureClosedRepeated {
		t.Fatalf("reason %s", r)
	}
	if e.opener.count() != 3 {
		t.Fatalf("a session was created while refused (%d)", e.opener.count())
	}
	// Works again after the window
	e.advance(2 * time.Second)
	e.start()
	if e.opener.count() != 4 {
		t.Fatalf("sessions %d", e.opener.count())
	}
	e.send(ipc.CtrlCaptureStop)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(e.logs.String(), "by=helper reason=capture_stop") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	logs := e.logs.String()
	for _, want := range []string{"by=external reason=session_closed", "by=helper reason=capture_stop",
		"closes=3 window=5m0s"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %q:\n%s", want, logs)
		}
	}
	if strings.Count(logs, "by=external") != 3 {
		t.Errorf("external ends: %d", strings.Count(logs, "by=external"))
	}
}

// The gateway is told about the stop also when its capture_stop arrives at the same moment. Repeated, because it is
// chance which of the two serve would take first
func TestClosedOutsideAsStopArrives(t *testing.T) {
	for range 12 {
		e := newServeEnv(t)
		e.start()
		sent := make(chan struct{})
		go func() { defer close(sent); e.gw.Send(&ipc.Control{Kind: ipc.CtrlCaptureStop}) }()
		close(e.opener.last().done)
		<-sent
		if r := e.waitFor(ipc.CtrlCaptureClosed).Reason; r != ipc.CaptureClosedExternal {
			t.Fatalf("reason %s", r)
		}
	}
}

// GNOME refuses to share a locked screen: the client is told that it is locked. Once it is unlocked, sharing starts
func TestLockedScreenReported(t *testing.T) {
	e := newServeEnv(t)
	lock := &fakeLock{l: scene.Locked}
	e.h.openLock = func() scene.LockSource { return lock }
	e.opener.err = errors.New("Session creation inhibited")
	e.send(ipc.CtrlCaptureStart)
	if c := e.waitFor(ipc.CtrlInputScene); c.Scene != ipc.SceneLocked {
		t.Fatalf("scene %s", c.Scene)
	}
	e.opener.mu.Lock()
	e.opener.err = nil
	e.opener.mu.Unlock()
	lock.set(scene.Unlocked)
	e.start()
}

// Locking the screen closes the session first; GNOME reports the lock a moment later. The client is told then. The
// reason stays external (sharing stays stopped, as after the stop button), and nothing is started again by itself
func TestLockedAfterClosedOutside(t *testing.T) {
	e := newServeEnv(t)
	lock := &fakeLock{l: scene.Unlocked}
	e.h.openLock = func() scene.LockSource { return lock }
	e.start()
	if r := e.closeOutside(); r != ipc.CaptureClosedExternal {
		t.Fatalf("reason %s", r)
	}
	time.Sleep(lockWatchEvery)
	lock.set(scene.Locked)
	if c := e.waitFor(ipc.CtrlInputScene); c.Scene != ipc.SceneLocked {
		t.Fatalf("scene %s", c.Scene)
	}
	lock.set(scene.Unlocked)
	time.Sleep(2 * lockWatchEvery)
	if e.opener.count() != 1 {
		t.Fatalf("sharing started again by itself (%d sessions)", e.opener.count())
	}
}

// After the stop button (the screen is not locked) no scene is reported; nor does the watch go on into the next session
func TestStopButtonReportsNoLock(t *testing.T) {
	e := newServeEnv(t)
	lock := &fakeLock{l: scene.Unlocked}
	e.h.openLock = func() scene.LockSource { return lock }
	quiet := func(what string) {
		t.Helper()
		timeout := time.After(3 * lockWatchEvery)
		for {
			select {
			case c := <-e.ctls:
				if c.Kind == ipc.CtrlInputScene {
					t.Fatalf("%s: scene %s reported", what, c.Scene)
				}
			case <-timeout:
				return
			}
		}
	}
	e.start()
	e.closeOutside()
	quiet("stopped")
	e.start() // "Reconnect" while the lock state is still being watched
	lock.set(scene.Locked)
	quiet("next session")
}

// Closes spread over more than the window do not reach the limit
func TestClosedOutsideSpreadOut(t *testing.T) {
	e := newServeEnv(t)
	for range 5 {
		e.start()
		if r := e.closeOutside(); r != ipc.CaptureClosedExternal {
			t.Fatalf("reason %s", r)
		}
		e.advance(externalCloseWindow/2 + time.Second)
	}
}
