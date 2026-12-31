package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	gwipc "github.com/jyz002xyz/y2-remote/gateway/internal/ipc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// testHelper is a fake helper: it records what the gateway sends and can send to the gateway.
type testHelper struct {
	mu   sync.Mutex
	conn *ipc.Conn
	got  chan ipc.Message
	path string
	stop func() // ends the helper (also done at the end of the test)
}

func startTestHelper(t *testing.T, path string, caps []string) *testHelper {
	t.Helper()
	return startTestHelperLayout(t, path, caps, "")
}

// startTestHelperLayout is startTestHelper for a helper that reports a keyboard layout.
func startTestHelperLayout(t *testing.T, path string, caps []string, hostLayout string) *testHelper {
	t.Helper()
	l, err := ipc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	h := &testHelper{got: make(chan ipc.Message, 64), path: path}
	go func() {
		nc, err := ipc.AcceptChecked(l)
		if err != nil {
			return
		}
		c, err := ipc.Handshake(nc, ipc.Hello{Role: ipc.RoleHelper, Platform: ipc.PlatformMock, Capabilities: caps, HostLayout: hostLayout}, 3*time.Second)
		if err != nil {
			nc.Close()
			return
		}
		h.mu.Lock()
		h.conn = c
		h.mu.Unlock()
		for {
			m, err := c.Recv()
			if err != nil {
				return
			}
			h.got <- m
		}
	}()
	h.stop = func() {
		l.Close()
		h.mu.Lock()
		if h.conn != nil {
			h.conn.Close()
		}
		h.mu.Unlock()
	}
	t.Cleanup(h.stop)
	return h
}

func (h *testHelper) send(t *testing.T, m ipc.Message) {
	t.Helper()
	h.mu.Lock()
	c := h.conn
	h.mu.Unlock()
	if err := c.Send(m); err != nil {
		t.Fatal(err)
	}
}

// nextControl waits for the next CONTROL of the kind (other messages are skipped).
func (h *testHelper) nextControl(t *testing.T, kind string, wait time.Duration) *ipc.Control {
	t.Helper()
	deadline := time.After(wait)
	for {
		select {
		case m := <-h.got:
			if c, ok := m.(*ipc.Control); ok && c.Kind == kind {
				return c
			}
		case <-deadline:
			return nil
		}
	}
}

// withHelper gives a test server a link to a fake helper with caps, and waits until it is connected.
func withHelper(t *testing.T, s *Server, caps []string) *testHelper {
	t.Helper()
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	h := startTestHelper(t, path, caps)
	s.cursor = newCursorRelay(s.cursorTarget)
	s.plidCh = make(chan struct{})
	s.link = gwipc.NewLink(path, gwipc.Handlers{OnControl: s.onHelperControl, OnSound: s.onHelperSound,
		OnStatus: func(gwipc.Status) { s.pushHelperStatus() }, OnCaptureStart: s.pushHelperState},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.link.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	for deadline := time.Now().Add(3 * time.Second); !s.link.Status().Connected; {
		if time.Now().After(deadline) {
			t.Fatal("the helper did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return h
}

func TestCountsQueueOrder(t *testing.T) {
	var q countsQueue
	var sent int
	send := func(ipc.Message) error { sent++; return nil }
	if _, err := q.request(send, false); err != nil { // reset: its reply is discarded
		t.Fatal(err)
	}
	ch, _ := q.request(send, true)
	q.deliver(ipc.InputCounts{Keys: 1}) // the reset's reply
	q.deliver(ipc.InputCounts{Keys: 2})
	if got := waitCounts(ch, time.Second); got == nil || got.Keys != 2 {
		t.Fatalf("got %+v", got)
	}
	q.deliver(ipc.InputCounts{Keys: 3}) // nobody asked: dropped
	// no reply in time: nil, and the late reply goes to the abandoned request, not to the next one
	ch, _ = q.request(send, true)
	if got := waitCounts(ch, 10*time.Millisecond); got != nil {
		t.Fatalf("got %+v", got)
	}
	ch2, _ := q.request(send, true)
	q.deliver(ipc.InputCounts{Keys: 4})
	q.deliver(ipc.InputCounts{Keys: 5})
	if got := waitCounts(ch2, time.Second); got == nil || got.Keys != 5 {
		t.Fatalf("got %+v", got)
	}
	q.request(send, true)
	q.reset()
	q.deliver(ipc.InputCounts{Keys: 6}) // after the helper reconnected: no open requests
	if sent != 5 || len(q.q) != 0 {
		t.Fatalf("sent %d, queue %d", sent, len(q.q))
	}
}

func TestInputRecord(t *testing.T) {
	own := rtc.InputCounts{Keys: 9, KeyFieldSends: 2, TextIBus: 1, TextIBusChars: 4, Buttons: 3, Wheels: 1}
	if got := inputRecord(own, false, nil); got != any(own) {
		t.Fatalf("without helper counting: %v", got)
	}
	h := &ipc.InputCounts{Keys: 5, TextIBus: 2, TextIBusChars: 7, TextClipboard: 1, TextClipboardChars: 3, SecureInputSends: 1}
	b, _ := json.Marshal(inputRecord(rtc.InputCounts{KeyFieldSends: 2, Buttons: 3, Wheels: 1}, true, h))
	want := `{"buttons":3,"keyfield_sends":2,"keys":5,"secure_input_sends":1,"text_clipboard":1,"text_clipboard_chars":3,"text_ibus":2,"text_ibus_chars":7,"wheels":1}`
	if string(b) != want {
		t.Fatalf("merged\n got  %s\n want %s", b, want)
	}
	b, _ = json.Marshal(inputRecord(rtc.InputCounts{KeyFieldSends: 2}, true, nil))
	if string(b) != `{"buttons":0,"helper_counts":"missing","keyfield_sends":2,"wheels":0}` {
		t.Fatalf("missing: %s", b)
	}
}

// The client_disconnected record carries only counts of clipboard transfers: no names, contents or sizes, and no log
// line mentions them
func TestAuditRecordHasNoClipboardDetails(t *testing.T) {
	const name, text = "quarterly-secret-plan.xlsx", "the secret clipboard text"
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tr := rtc.NewClipTracker(DefaultClipPolicy, nil)
	step := func(m rtc.ClipClientMsg) {
		if _, err := tr.FromClient(m); err != nil {
			t.Fatal(err)
		}
	}
	helper := func(m ipc.Message) {
		if _, err := tr.FromHelper(m); err != nil {
			t.Fatal(err)
		}
	}
	// a file to the host
	step(rtc.ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: ipc.ClipFile, Items: []ipc.ClipItem{{Size: int64(len(text)), Name: name}}}})
	helper(&ipc.ClipControl{Kind: ipc.ClipAccept, ID: 1})
	step(rtc.ClipClientMsg{Chunk: &ipc.ClipData{ID: 1, Data: []byte(text)}})
	step(rtc.ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1}})
	helper(&ipc.ClipControl{Kind: ipc.ClipDone, ID: 1, Names: []string{name}})
	// text to the client
	step(rtc.ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText}})
	helper(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 2, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: int64(len(text))}}})
	step(rtc.ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipAccept, ID: 2}})
	helper(&ipc.ClipData{ID: 2, Data: []byte(text)})
	helper(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 2})
	step(rtc.ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipDone, ID: 2}})

	path := filepath.Join(t.TempDir(), "state", "audit.log")
	a, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ss := newTestSession()
	ss.log = log
	rec := ss.disconnectRecord(time.Now())
	addSessionCounts(rec, rtc.InputCounts{}, false, nil, tr.Counts())
	a.Write("client_disconnected", rec)
	a.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := string(b)
	if !strings.Contains(line, `"clipboard":{"to_client":{"file":0,"image":0,"text":1},"to_host":{"file":1,"image":0,"text":0}}`) &&
		!strings.Contains(line, `"clipboard":{"to_host":{"text":0,"image":0,"file":1},"to_client":{"text":1,"image":0,"file":0}}`) {
		t.Fatalf("clipboard counts missing: %s", line)
	}
	// The clipboard object holds exactly the counts (no sizes or other fields)
	var parsed struct {
		Clipboard map[string]map[string]uint64 `json:"clipboard"`
	}
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]uint64{"to_host": {"text": 0, "image": 0, "file": 1}, "to_client": {"text": 1, "image": 0, "file": 0}}
	if !reflect.DeepEqual(parsed.Clipboard, want) {
		t.Fatalf("clipboard %v", parsed.Clipboard)
	}
	for _, bad := range []string{name, text, "secret", `"size"`, strings.TrimSuffix(name, ".xlsx")} {
		if strings.Contains(line, bad) {
			t.Fatalf("the audit record contains %q: %s", bad, line)
		}
		if strings.Contains(logs.String(), bad) {
			t.Fatalf("the log contains %q: %s", bad, logs.String())
		}
	}
}

// input_scene and secure_input_refused reach the client without any log line; the last scene is kept for replay and
// forgotten when the helper disconnects
func TestInputSceneForwarded(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var mu sync.Mutex
	var sent []string
	s.testToClient = func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
	}
	withHelper(t, s, []string{ipc.CapSecureInput})
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: ipc.ScenePassword})
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlSecureInputRefused})
	mu.Lock()
	got := strings.Join(sent, " ")
	mu.Unlock()
	if !strings.Contains(got, `{"scene":"password","type":"input_scene"}`) || !strings.Contains(got, `{"type":"secure_input_refused"}`) {
		t.Fatalf("to the client: %s", got)
	}
	if s.inputScene != ipc.ScenePassword {
		t.Fatalf("scene kept: %q", s.inputScene)
	}
	for _, bad := range []string{"password", "scene", "refused"} {
		if strings.Contains(logs.String(), bad) {
			t.Fatalf("logged %q: %s", bad, logs.String())
		}
	}
}

// text_undelivered reaches the client as it is; the gateway does not log it (the helper does)
func TestTextUndeliveredForwarded(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var mu sync.Mutex
	var sent []string
	s.testToClient = func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
	}
	withHelper(t, s, nil)
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlTextUndelivered})
	mu.Lock()
	got := strings.Join(sent, " ")
	mu.Unlock()
	if !strings.Contains(got, `{"type":"text_undelivered"}`) {
		t.Fatalf("to the client: %s", got)
	}
	if strings.Contains(logs.String(), "undelivered") {
		t.Fatalf("logged: %s", logs.String())
	}
}

// On Windows a switch to the lock screen or a UAC prompt and back writes nothing above Debug: the reports of the
// helper that takes over come again each time
func TestHelperSwitchNotLogged(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, nil))
	s.testToClient = func(any) {}
	s.helperLevel = slog.LevelDebug // as New sets it on Windows
	s.textMethodLog = newTextMethodLog()
	withHelper(t, s, nil)
	before := logs.String()
	for i := range 4 {
		method, scene := ipc.TextMethodClipboard, ipc.SceneNormal
		if i%2 == 1 {
			method, scene = ipc.TextMethodKeyEvent, ipc.SceneLocked
		}
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: method, Methods: []string{method}})
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: ipc.CursorModeClient, Modes: []string{ipc.CursorModeClient}})
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputScene, Scene: scene})
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(i%2 == 0)})
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: 1280, Height: 720, FPS: i})
	}
	if got := logs.String(); got != before {
		t.Fatalf("logged: %s", strings.TrimPrefix(got, before))
	}
}

// input_blocked reaches the client, is logged once per change (without any window or program name; the message has
// none) and is kept for replay until capturing stops
func TestInputBlockedForwarded(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var mu sync.Mutex
	var sent []string
	s.testToClient = func(v any) {
		b, _ := json.Marshal(v)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
	}
	withHelper(t, s, nil)
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(true)})
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(true)})
	s.mu.Lock()
	kept := s.inputBlocked
	s.mu.Unlock()
	if !kept {
		t.Fatal("input_blocked not kept for replay")
	}
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(false)})
	mu.Lock()
	got := strings.Join(sent, " ")
	mu.Unlock()
	if !strings.Contains(got, `{"active":true,"type":"input_blocked"}`) || !strings.Contains(got, `{"active":false,"type":"input_blocked"}`) {
		t.Fatalf("to the client: %s", got)
	}
	if n := strings.Count(logs.String(), "injected input blocked"); n != 2 {
		t.Fatalf("logged %d times (want one line per change): %s", n, logs.String())
	}
	// Stopping the capture forgets it (the helper starts from "not blocked" in the next sharing period)
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlInputBlocked, Active: new(true)})
	s.updateCapture()
	s.mu.Lock()
	kept = s.inputBlocked
	s.mu.Unlock()
	if kept {
		t.Fatal("input_blocked kept after capturing stopped")
	}
}

// no_picture reaches the client, is logged once per reason, and is kept for a client that connects later until a video
// frame arrives or capturing stops; a helper that connects again does not end it
func TestNoPictureForwarded(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var mu sync.Mutex
	var sent []string
	s.testToClient = func(v any) {
		if m, ok := v.(map[string]any); ok && m["type"] == "no_picture" {
			mu.Lock()
			sent = append(sent, m["reason"].(string))
			mu.Unlock()
		}
	}
	withHelper(t, s, nil)
	frame := func() { s.onHelperVideo(&ipc.VideoFrame{Data: []byte{0, 0, 0, 1, 0x41}}) }
	frame()
	for _, r := range []string{ipc.NoPictureFailed, ipc.NoPictureFailed, ipc.NoPictureDisplayOff} {
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: r})
	}
	s.pushHelperStatus()
	if r := s.noPicture.Load(); r == nil || *r != ipc.NoPictureDisplayOff {
		t.Fatal("no_picture not kept")
	}
	frame()
	frame()
	mu.Lock()
	got := strings.Join(sent, ",")
	mu.Unlock()
	if got != "failed,failed,display_off," || s.noPicture.Load() != nil {
		t.Fatalf("to the client: %q", got)
	}
	if n := strings.Count(logs.String(), "has no picture"); n != 2 {
		t.Fatalf("logged %d times (want one line per reason): %s", n, logs.String())
	}
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: ipc.NoPictureFailed})
	s.updateCapture() // no client: capturing stops
	if s.noPicture.Load() != nil {
		t.Fatal("no_picture kept after capturing stopped")
	}
}

// A device that connects after the helper told why there is no picture, or no lock after use, hears it too
func TestNoPictureToLaterDevice(t *testing.T) {
	r := newSoundRig(t, base())
	r.device(t) // keeps the screen shared
	r.onHelperControl(&ipc.Control{Kind: ipc.CtrlNoPicture, Reason: ipc.NoPictureDisplayOff})
	r.onHelperControl(&ipc.Control{Kind: ipc.CtrlNoLock, Reason: ipc.NoLockUnclear})
	d := r.device(t)
	want := map[string]string{`"no_picture"`: `"display_off"`, `"no_lock"`: `"unclear"`}
	for end := time.After(5 * time.Second); len(want) > 0; {
		select {
		case m := <-d.told:
			for kind, reason := range want {
				if strings.Contains(m, kind) {
					if !strings.Contains(m, reason) {
						t.Fatal(m)
					}
					delete(want, kind)
				}
			}
		case <-end:
			t.Fatalf("not told: %v", want)
		}
	}
}

// no_lock is for the devices of this use: what the helper said does not outlive the sharing
func TestNoLockEnds(t *testing.T) {
	s := newTestServer(t, base())
	s.onHelperControl(&ipc.Control{Kind: ipc.CtrlNoLock, Reason: ipc.NoLockFailed})
	if s.noLock != ipc.NoLockFailed {
		t.Fatal("not kept")
	}
	if s.updateCapture(); s.noLock != "" { // no client: capturing stops
		t.Error("kept after capturing stopped")
	}
}

// host_layout and clip_policy reach a helper with the capabilities when it connects and when settings change; never a
// helper without them
func TestHelperStatePushed(t *testing.T) {
	s := newTestServer(t, base())
	h := withHelper(t, s, []string{ipc.CapSecureInput, ipc.CapClipboard, ipc.CapClipboardFiles})
	if c := h.nextControl(t, ipc.CtrlHostLayout, 3*time.Second); c == nil || c.Layout != ipc.LayoutUS {
		t.Fatalf("host_layout on connect: %+v", c)
	}
	l := s.liveNow()
	l.HostLayout, l.HostLayoutSet = "jp", true
	l.Clip = DefaultClipPolicy
	l.Clip.ToClient = []string{}
	s.ApplyLive(l)
	// both the layout and the clipboard policy (CLIP_CONTROL) arrive
	deadline := time.After(3 * time.Second)
	for layout, policy := false, false; !layout || !policy; {
		select {
		case m := <-h.got:
			switch c := m.(type) {
			case *ipc.ClipControl:
				policy = policy || c.Kind == ipc.ClipPolicyKind && len(c.Policy.ToClient) == 0 && len(c.Policy.ToHost) == 3
			case *ipc.Control:
				layout = layout || c.Kind == ipc.CtrlHostLayout && c.Layout == ipc.LayoutJP
			}
		case <-deadline:
			t.Fatalf("after the change: host_layout jp %v, clip_policy %v", layout, policy)
		}
	}

	s2 := newTestServer(t, base())
	h2 := withHelper(t, s2, []string{ipc.CapTextInput})
	s2.ApplyLive(s2.liveNow())
	select {
	case m := <-h2.got:
		t.Fatalf("a helper without the capabilities got %T %+v", m, m)
	case <-time.After(300 * time.Millisecond):
	}
	if p := s2.clipServerPolicy(); len(p.ToHost) != 0 || len(p.ToClient) != 0 {
		t.Fatalf("a helper without clipboard: the client must see both lists empty: %+v", p)
	}
}

// A helper with clipboard but without clipboard_files (the Windows helper) gets, and its client sees, the policy
// without files; the configured policy itself is unchanged
func TestClipPolicyWithoutFiles(t *testing.T) {
	s := newTestServer(t, base())
	h := withHelper(t, s, []string{ipc.CapClipboard})
	l := s.liveNow()
	l.Clip = DefaultClipPolicy
	s.ApplyLive(l)
	deadline := time.After(3 * time.Second)
	for got := false; !got; {
		select {
		case m := <-h.got:
			if c, ok := m.(*ipc.ClipControl); ok && c.Kind == ipc.ClipPolicyKind {
				if slices.Contains(c.Policy.ToHost, ipc.ClipFile) || slices.Contains(c.Policy.ToClient, ipc.ClipFile) ||
					len(c.Policy.ToHost) != 2 || len(c.Policy.ToClient) != 2 {
					t.Fatalf("clip_policy to a helper without clipboard_files: %+v", c.Policy)
				}
				got = true
			}
		case <-deadline:
			t.Fatal("no clip_policy")
		}
	}
	if p := s.clipServerPolicy(); slices.Contains(p.ToHost, ipc.ClipFile) || slices.Contains(p.ToClient, ipc.ClipFile) {
		t.Fatalf("client policy %+v", p)
	}
	if !slices.Contains(s.liveNow().Clip.ToHost, ipc.ClipFile) {
		t.Fatal("the configured policy was changed")
	}
}

// A client connection asks a helper with input_counts to reset its counts; a disconnect asks for them
func TestInputCountsRequestedOnConnect(t *testing.T) {
	s := newTestServer(t, base())
	h := withHelper(t, s, []string{ipc.CapInputCounts})
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ws := dialWS(t, srv.URL, c)
	defer ws.CloseNow()
	if h.nextControl(t, ipc.CtrlInputCountsRequest, 3*time.Second) == nil {
		t.Fatal("no input_counts_request on connect")
	}
	// the reply to the reset is discarded; a later request gets its own reply
	h.send(t, &ipc.Control{Kind: ipc.CtrlInputCounts, Counts: &ipc.InputCounts{Keys: 100}})
	time.Sleep(100 * time.Millisecond)
	ch, err := s.counts.request(s.link.Send, true)
	if err != nil {
		t.Fatal(err)
	}
	if h.nextControl(t, ipc.CtrlInputCountsRequest, 3*time.Second) == nil {
		t.Fatal("no request")
	}
	h.send(t, &ipc.Control{Kind: ipc.CtrlInputCounts, Counts: &ipc.InputCounts{Keys: 7}})
	if got := waitCounts(ch, 3*time.Second); got == nil || got.Keys != 7 {
		t.Fatalf("got %+v", got)
	}
	// without a reply: missing after the wait
	ch, _ = s.counts.request(s.link.Send, true)
	start := time.Now()
	if got := waitCounts(ch, inputCountsWait); got != nil {
		t.Fatalf("got %+v", got)
	}
	if d := time.Since(start); d < inputCountsWait || d > 3*inputCountsWait {
		t.Fatalf("waited %v", d)
	}
}

// capture_closed: forwarded to the client and logged with the reason only; a connection that asks to resume starts
// capturing again although a client was connected all along (more in stopped_test.go). Without it, a replacing connection sends nothing
func TestCaptureClosed(t *testing.T) {
	for _, closed := range []bool{false, true} {
		s := newTestServer(t, base())
		logs := &lockedBuffer{}
		s.log = slog.New(slog.NewTextHandler(logs, nil))
		var mu sync.Mutex
		var sent []string
		s.testToClient = func(v any) {
			b, _ := json.Marshal(v)
			mu.Lock()
			sent = append(sent, string(b))
			mu.Unlock()
		}
		h := withHelper(t, s, []string{ipc.CapCaptureOnDemand, ipc.CapCaptureRecreate})
		c := login(t, s)
		srv := httptest.NewServer(s.Handler())
		ws1 := dialWS(t, srv.URL, c)
		if h.nextControl(t, ipc.CtrlCaptureStart, 3*time.Second) == nil {
			t.Fatal("no capture_start for the first client")
		}
		if closed {
			h.send(t, &ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
			for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				mu.Lock()
				n := strings.Contains(strings.Join(sent, " "), "capture_closed")
				mu.Unlock()
				if n || time.Now().After(deadline) {
					break
				}
			}
			mu.Lock()
			got := strings.Join(sent, " ")
			mu.Unlock()
			if !strings.Contains(got, `{"reason":"external","type":"capture_closed"}`) {
				t.Fatalf("to the client: %s", got)
			}
			if !strings.Contains(logs.String(), "the host closed screen sharing") || !strings.Contains(logs.String(), "reason=external") {
				t.Fatalf("log: %s", logs.String())
			}
			// the existing client does not restart capturing by itself
			if h.nextControl(t, ipc.CtrlCaptureStart, 300*time.Millisecond) != nil {
				t.Fatal("capture_start without a new connection")
			}
		}
		// a new connection replaces the first one (clients never reach 0); after capture_closed it is "Reconnect"
		query := ""
		if closed {
			query = "?resume=1"
		}
		ws2 := dialWSQuery(t, srv.URL, query, c)
		got := h.nextControl(t, ipc.CtrlCaptureStart, time.Second)
		if closed && got == nil {
			t.Fatal("no capture_start after capture_closed")
		}
		if !closed && got != nil {
			t.Fatal("capture_start sent again without capture_closed")
		}
		ws1.CloseNow()
		ws2.CloseNow()
		srv.Close()
	}
}
