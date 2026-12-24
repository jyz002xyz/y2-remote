package rtc

import (
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestParseClientMessageValid(t *testing.T) {
	cases := []struct {
		label, data string
		want        ipc.Message
		seq         uint64
	}{
		{LabelMotion, `{"x":0.5,"y":1}`, &ipc.Motion{X: 0.5, Y: 1}, 0},
		{LabelInput, `{"seq":1,"t":"button","x":0.25,"y":0.75,"b":1}`, &ipc.Button{Seq: ipc.Seq{N: 1}, X: 0.25, Y: 0.75, Buttons: 1}, 1},
		{LabelInput, `{"seq":2,"t":"button","x":0,"y":0,"b":0}`, &ipc.Button{Seq: ipc.Seq{N: 2}}, 2},
		{LabelInput, `{"seq":3,"t":"wheel","x":0.5,"y":0.5,"dy":-120}`, &ipc.Wheel{Seq: ipc.Seq{N: 3}, X: 0.5, Y: 0.5, DY: -120}, 3},
		{LabelInput, `{"seq":4,"t":"key","code":"ShiftLeft","down":true,"mods":1}`, &ipc.Key{Seq: ipc.Seq{N: 4}, Code: "ShiftLeft", Down: true, Mods: 1}, 4},
		{LabelInput, `{"seq":5,"t":"key","code":"KeyA","down":false}`, &ipc.Key{Seq: ipc.Seq{N: 5}, Code: "KeyA"}, 5},
		// Japanese (multi-byte UTF-8) committed text on purpose
		{LabelInput, `{"seq":6,"t":"text","text":"変換済み\n"}`, &ipc.Text{Seq: ipc.Seq{N: 6}, Text: "変換済み\n"}, 6},
		{LabelInput, `{"seq":7,"t":"release_all"}`, &ipc.Control{Kind: ipc.CtrlReleaseAll}, 7},
		{LabelControl, `{"type":"keyframe_request"}`, &ipc.Control{Kind: ipc.CtrlKeyframeRequest}, 0},
		{LabelControl, `{"type":"set_video","width":1920,"height":1080,"fps":30}`, &ipc.Control{Kind: ipc.CtrlSetVideo, Width: 1920, Height: 1080, FPS: 30}, 0},
		{LabelControl, `{"type":"set_text_method","method":"clipboard"}`, &ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodClipboard}, 0},
		{LabelControl, `{"type":"set_text_method","method":"ibus"}`, &ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodIBus}, 0},
		{LabelControl, `{"type":"set_cursor_mode","mode":"embedded"}`, &ipc.Control{Kind: ipc.CtrlSetCursorMode, Mode: ipc.CursorModeEmbedded}, 0},
		{LabelControl, `{"type":"set_cursor_mode","mode":"client"}`, &ipc.Control{Kind: ipc.CtrlSetCursorMode, Mode: ipc.CursorModeClient}, 0},
	}
	for _, c := range cases {
		got, meta, err := ParseClientMessage(c.label, []byte(c.data))
		seq := meta.Seq
		if err != nil {
			t.Errorf("%s %s: %v", c.label, c.data, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) || seq != c.seq {
			t.Errorf("%s %s: got %#v seq=%d want %#v seq=%d", c.label, c.data, got, seq, c.want, c.seq)
		}
	}
}

func TestParseClientMessageInvalid(t *testing.T) {
	cases := []struct{ label, data string }{
		{LabelMotion, `{"x":1.5,"y":0}`},
		{LabelMotion, `{"x":-0.1,"y":0}`},
		{LabelMotion, `{"y":0}`},
		{LabelMotion, `{"x":0,"y":0,"b":1}`}, // buttons are sent on input
		{LabelMotion, `{"x":0,"y":0}{}`},
		{LabelMotion, `not json`},
		{LabelInput, `{"t":"key","code":"KeyA","down":true}`},          // no seq
		{LabelInput, `{"seq":0,"t":"key","code":"KeyA","down":true}`},  // seq 0
		{LabelInput, `{"seq":-1,"t":"key","code":"KeyA","down":true}`}, // negative
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA"}`},              // no down
		{LabelInput, `{"seq":1,"t":"key","code":"<script>","down":true}`},
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true,"mods":128}`},
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true,"x":0.5}`}, // unrelated field
		{LabelInput, `{"seq":1,"t":"button","x":0,"y":0}`},                    // no b
		{LabelInput, `{"seq":1,"t":"button","x":0,"y":0,"b":64}`},
		{LabelInput, `{"seq":1,"t":"button","x":2,"y":0,"b":1}`},
		{LabelInput, `{"seq":1,"t":"wheel","x":0,"y":0}`}, // zero delta
		{LabelInput, `{"seq":1,"t":"wheel","x":0,"y":0,"dy":40000}`},
		{LabelInput, `{"seq":1,"t":"text","text":""}`},
		{LabelInput, `{"seq":1,"t":"text","text":"\u001b[2J"}`},
		{LabelInput, `{"seq":1,"t":"text","text":"` + strings.Repeat("a", ipc.MaxTextBytes+1) + `"}`},
		{LabelInput, `{"seq":1,"t":"release_all","code":"KeyA"}`},
		{LabelInput, `{"seq":1,"t":"pointer","x":0,"y":0}`},
		{LabelControl, `{"type":"video_info","width":640,"height":480,"fps":30}`},
		{LabelControl, `{"type":"ime_reverted"}`}, // helper -> gateway notification; the client cannot send it
		{LabelControl, `{"type":"input_echo"}`},
		{LabelControl, `{"type":"release_all"}`}, // release_all goes on input (to keep it in order with input)
		{LabelControl, `{"type":"set_video","width":1,"height":1,"fps":30}`},
		{LabelControl, `{"type":"set_text_method"}`},                          // no method
		{LabelControl, `{"type":"set_text_method","method":"xim"}`},           // unknown method
		{LabelControl, `{"type":"set_text_method","method":"ibus","fps":30}`}, // unrelated field
		{LabelControl, `{"type":"set_text_method","method":"ibus","mode":"client"}`},
		{LabelControl, `{"type":"set_cursor_mode"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"software"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"client","method":"ibus"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"client","modes":["client"]}`},
		{LabelControl, `{"type":"cursor_mode","mode":"client"}`}, // helper -> client type
		{LabelControl, `{"type":"keyframe_request","mode":"client"}`},
		{LabelControl, `{"type":"client_event","event":"page_hidden","mode":"client"}`},
		{LabelCursor, `{"id":1,"x":0.5,"y":0.5}`},                               // the cursor channel is send-only from the gateway
		{LabelControl, `{"type":"set_text_method","method":"ibus","name":"x"}`}, // unrelated field
		{LabelControl, `{"type":"set_text_method","method":"ibus","methods":["ibus"]}`},
		{LabelControl, `{"type":"text_method","method":"ibus"}`}, // a helper notification cannot be sent by the client
		{LabelControl, `{"type":"keyframe_request","method":"ibus"}`},
		{LabelControl, `{"type":"client_error","where":"x","name":"Y","method":"ibus"}`},
		{"pointer", `{"x":0,"y":0}`}, // v0 label
		{"key", `{"code":"KeyA","down":true}`},
	}
	for _, c := range cases {
		if _, _, err := ParseClientMessage(c.label, []byte(c.data)); err == nil {
			t.Errorf("%s %q should be rejected", c.label, c.data)
		}
	}
}

// TEXT of exactly 1024 bytes is accepted
func TestParseTextLimit(t *testing.T) {
	// a 3-byte UTF-8 character on purpose, to fill the byte limit exactly
	data := `{"seq":1,"t":"text","text":"` + strings.Repeat("あ", 341) + `a"}` // 341*3+1 = 1024
	if _, _, err := ParseClientMessage(LabelInput, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

type nopWriter struct{}

func (nopWriter) WriteSample(media.Sample) error { return nil }

// testPeer creates a peer for testing only the input handling, without a PeerConnection.
// testPeer's rate limits use a frozen clock (so that tokens are not refilled mid-test on slow machines or with -race)
func testPeer(sink Sink, inputRate float64) *Peer {
	t0 := time.Now()
	frozen := func() time.Time { return t0 }
	return &Peer{
		sink: sink, log: discardLogger(),
		video:    newVideoQueue(nopWriter{}, func() {}),
		motionRL: ratelimit.New(MotionRate, 0).WithClock(frozen),
		inputRL:  ratelimit.New(inputRate, 0).WithClock(frozen),
		errorRL:  ratelimit.New(ClientErrorRate, ClientErrorBurst).WithClock(frozen),
		eventRL:  ratelimit.New(ClientEventRate, ClientEventBurst).WithClock(frozen),
		ctrlRL:   ratelimit.New(ControlRate, ControlBurst).WithClock(frozen),

		releaseRL: ratelimit.New(ReleaseRate, ReleaseBurst).WithClock(frozen),
		clipRL:    ratelimit.New(ClipMessageRate, ClipMessageBurst).WithClock(frozen),

		channels: map[string]*webrtc.DataChannel{},
		heldKeys: map[string]bool{},
		logAt:    map[string]time.Time{},
		clip:     NewClipTracker(offClipPolicy(), frozen),
		clipDone: make(chan struct{}),
	}
}

// Control messages over the rate are dropped without ending the connection
func TestControlRate(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, InputRate)
	for range ControlBurst + 20 {
		if err := send(t, p, LabelControl, `{"type":"keyframe_request"}`); err != nil {
			t.Fatal(err)
		}
	}
	if sink.kf != ControlBurst {
		t.Fatalf("%d keyframe requests passed on, want %d", sink.kf, ControlBurst)
	}
	if err := send(t, p, LabelControl, `{"type":"set_cursor_mode","mode":"client"}`); err != nil || len(sink.sent()) != 0 {
		t.Fatalf("over the rate: %v, passed on %d", err, len(sink.sent()))
	}
}

func send(t *testing.T, p *Peer, label, data string) error {
	t.Helper()
	return p.handle(label, webrtc.DataChannelMessage{IsString: true, Data: []byte(data)})
}

func keyMsg(seq int, code string, down bool) string {
	return `{"seq":` + strconv.Itoa(seq) + `,"t":"key","code":"` + code + `","down":` + strconv.FormatBool(down) + `}`
}

func codes(msgs []ipc.Message) []string {
	var out []string
	for _, m := range msgs {
		switch v := m.(type) {
		case *ipc.Key:
			s := v.Code + ":up"
			if v.Down {
				s = v.Code + ":down"
			}
			out = append(out, s)
		case *ipc.Control:
			out = append(out, v.Kind)
		default:
			out = append(out, m.Type().String())
		}
	}
	return out
}

// Gaps, regressions and duplicates are discarded and counted. After a gap the baseline advances and later messages pass
func TestInputSequence(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	steps := []struct {
		seq  int
		code string
		ok   bool
	}{
		{1, "KeyA", true},
		{2, "KeyB", true},
		{2, "KeyC", false}, // duplicate
		{1, "KeyD", false}, // regression
		{5, "KeyE", false}, // gap (3 and 4 are missing)
		{6, "KeyF", true},  // passes because the baseline advanced to 5
	}
	for _, s := range steps {
		err := send(t, p, LabelInput, keyMsg(s.seq, s.code, true))
		if s.ok != (err == nil) {
			t.Errorf("seq=%d: err=%v", s.seq, err)
		}
		if !s.ok && !errors.Is(err, errSeq) {
			t.Errorf("seq=%d: expected errSeq: %v", s.seq, err)
		}
	}
	if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"KeyA:down", "KeyB:down", "KeyF:down"}) {
		t.Fatalf("sent: %v", got)
	}
	if st := p.Stats(); st.SeqErrors != 3 {
		t.Fatalf("SeqErrors=%d, want 3", st.SeqErrors)
	}
}

// Input over the rate is discarded and counted, but releases of held keys and buttons pass
func TestInputRateLimitKeepsReleases(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, 4) // burst of 4
	seq := 0
	next := func() int { seq++; return seq }
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyA", true))
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyB", true))
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyC", true))
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":3}`) // the burst is used up here
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyD", true))                                          // discarded
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyZ", false))                                         // release of a key not held is rate limited -> discarded
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyA", false))                                         // release of a held key passes
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":1}`) // partial button release passes too
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":5}`) // a new press is discarded
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"text","text":"x"}`)              // discarded
	got := codes(rec.sent())
	if !reflect.DeepEqual(got, []string{"KeyA:down", "KeyB:down", "KeyC:down", "BUTTON", "KeyA:up", "BUTTON"}) {
		t.Fatalf("sent: %v", got)
	}
	if st := p.Stats(); st.InputDropped != 4 || st.SeqErrors != 0 {
		t.Fatalf("stats: %+v", st)
	}
}

func TestMotionRateLimit(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	for range MotionRate + 10 {
		_ = send(t, p, LabelMotion, `{"x":0.5,"y":0.5}`)
	}
	if n := len(rec.sent()); n != MotionRate {
		t.Fatalf("passed %d, want %d", n, MotionRate)
	}
	if st := p.Stats(); st.MotionDropped != 10 {
		t.Fatalf("MotionDropped=%d", st.MotionDropped)
	}
}

// release_all: a client request is always sent; on disconnect it is sent once, only if input was sent
func TestReleaseAll(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	var reasons []string
	p.hooks.OnReleaseAll = func(r string) { reasons = append(reasons, r) }

	p.releaseAll("input DataChannel closed") // not sent if nothing was sent
	if len(rec.sent()) != 0 {
		t.Fatal("release_all is not needed without input")
	}
	_ = send(t, p, LabelInput, keyMsg(1, "KeyA", true))
	_ = send(t, p, LabelInput, `{"seq":2,"t":"button","x":0.5,"y":0.5,"b":1}`)
	_ = send(t, p, LabelInput, `{"seq":3,"t":"release_all"}`)
	if len(p.heldKeys) != 0 || p.buttons != 0 {
		t.Fatal("pressed state should be empty after release_all")
	}
	_ = send(t, p, LabelInput, keyMsg(4, "KeyB", true))
	p.releaseAll("input DataChannel closed")
	p.releaseAll("peer closed") // just sent, so the second one is not sent
	got := codes(rec.sent())
	want := []string{"KeyA:down", "BUTTON", "release_all", "KeyB:down", "release_all"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if !reflect.DeepEqual(reasons, []string{"client request", "input DataChannel closed"}) {
		t.Fatalf("reasons: %v", reasons)
	}
}

type blockWriter struct{ ch chan struct{} }

func (b blockWriter) WriteSample(media.Sample) error { <-b.ch; return nil }

// Backpressure: when the queue overflows, drop until the next keyframe and request a keyframe
func TestVideoQueueBackpressure(t *testing.T) {
	block := blockWriter{make(chan struct{})}
	kf := make(chan struct{}, 10)
	v := newVideoQueue(block, func() { kf <- struct{}{} })
	defer func() { close(block.ch); v.close() }()

	s := media.Sample{Data: []byte{0, 0, 1, 0x65}}
	v.enqueue(s, false) // waiting for a keyframe right after connecting is not counted as dropped
	if v.Dropped() != 0 {
		t.Fatal("P-frames right after connecting should not be counted")
	}
	v.enqueue(s, true) // the send goroutine takes it and blocks
	for i := 0; i < VideoQueueLen+2; i++ {
		v.enqueue(s, false)
	}
	if v.Dropped() == 0 {
		t.Fatal("overflowed frames were not counted")
	}
	select {
	case <-kf:
	case <-time.After(time.Second):
		t.Fatal("no keyframe was requested on overflow")
	}
	d := v.Dropped()
	v.enqueue(s, false) // dropped until the keyframe
	if v.Dropped() != d+1 {
		t.Fatal("P-frames while waiting for a keyframe should be dropped and counted")
	}
}

func TestFingerprintFormat(t *testing.T) {
	fp := Fingerprint([]byte("x"))
	if len(fp) != 32*3-1 || strings.ToUpper(fp) != fp || strings.Count(fp, ":") != 31 {
		t.Fatalf("format differs from SDP a=fingerprint: %s", fp)
	}
	sdp := "v=0\r\na=fingerprint:sha-256 " + fp + "\r\n"
	if m := fingerprintRE.FindStringSubmatch(sdp); m == nil || m[1] != fp {
		t.Fatalf("cannot extract from SDP: %v", m)
	}
}

// The input path (src) is optional and its format is restricted. It is not carried over IPC
func TestParseInputSrc(t *testing.T) {
	ok := []string{"keydown", "keyup", "compositionend", "beforeinput.insertText", "beforeinput.insertReplacementText", "input.insertText"}
	for _, src := range ok {
		m, meta, err := ParseClientMessage(LabelInput, []byte(`{"seq":1,"t":"text","text":"a","src":"`+src+`"}`))
		if err != nil || meta.Src != src || !reflect.DeepEqual(m, &ipc.Text{Seq: ipc.Seq{N: 1}, Text: "a"}) {
			t.Errorf("%s: %#v %+v %v", src, m, meta, err)
		}
	}
	bad := []string{"KeyDown", "key down", "a.b.c", "<x>", "keydown.", strings.Repeat("a", 25), "beforeinput.insert-Text", "1abc"}
	for _, src := range bad {
		if _, _, err := ParseClientMessage(LabelInput, []byte(`{"seq":1,"t":"key","code":"KeyA","down":true,"src":"`+src+`"}`)); err == nil {
			t.Errorf("src %q should be rejected", src)
		}
	}
}

// Exception reports (client_error) accept only alphanumeric names and locations, and are not sent over IPC
func TestParseClientError(t *testing.T) {
	m, meta, err := ParseClientMessage(LabelControl, []byte(`{"type":"client_error","where":"setPointerCapture","name":"NotFoundError"}`))
	if err != nil || m != nil || meta.ClientError == nil || *meta.ClientError != (ClientError{"setPointerCapture", "NotFoundError"}) {
		t.Fatalf("%#v %+v %v", m, meta, err)
	}
	bad := []string{
		`{"type":"client_error","where":"focus","name":"Not Found"}`,
		`{"type":"client_error","where":"focus","name":"Error: \u001b[31m"}`,
		`{"type":"client_error","where":"focus","name":""}`,
		`{"type":"client_error","where":"","name":"TypeError"}`,
		`{"type":"client_error","where":"focus","name":"` + strings.Repeat("A", 49) + `"}`,
		`{"type":"client_error","where":"` + strings.Repeat("a", 33) + `","name":"TypeError"}`,
		`{"type":"client_error","where":"focus","name":"TypeError","fps":30}`,
		`{"type":"client_error","where":"focus","name":"TypeError","message":"x"}`,
		`{"type":"keyframe_request","name":"TypeError"}`,
	}
	for _, d := range bad {
		if _, _, err := ParseClientMessage(LabelControl, []byte(d)); err == nil {
			t.Errorf("%s should be rejected", d)
		}
	}
}

// Event notifications (client_event) accept only fixed names, and are not sent over IPC
func TestParseClientEvent(t *testing.T) {
	for ev := range ClientEvents {
		m, meta, err := ParseClientMessage(LabelControl, []byte(`{"type":"client_event","event":"`+ev+`"}`))
		if err != nil || m != nil || meta.ClientEvent != ev {
			t.Fatalf("%s: %#v %+v %v", ev, m, meta, err)
		}
	}
	bad := []string{
		`{"type":"client_event"}`,
		`{"type":"client_event","event":""}`,
		`{"type":"client_event","event":"close_whatever"}`,
		`{"type":"client_event","event":"page_hidden\u001b"}`,
		`{"type":"client_event","event":"page_hidden","name":"X"}`,
		`{"type":"client_event","event":"page_hidden","fps":1}`,
		`{"type":"client_event","event":"page_hidden","reason":"x"}`,
		`{"type":"keyframe_request","event":"page_hidden"}`,
		`{"type":"client_error","where":"x","name":"Y","event":"page_hidden"}`,
	}
	for _, d := range bad {
		if _, _, err := ParseClientMessage(LabelControl, []byte(d)); err == nil {
			t.Errorf("%s should be rejected", d)
		}
	}
	if !IsCloseEvent("close_reconnect") || IsCloseEvent("page_hidden") || IsCloseEvent("close_x") {
		t.Error("IsCloseEvent returned the wrong result")
	}
}

// Event notifications go to the hook and not to the helper. Those over the rate limit (burst 10) are discarded
func TestClientEventHook(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, 1000)
	var got []string
	p.hooks.OnClientEvent = func(ev string) { got = append(got, ev) }
	for i := 0; i < ClientEventBurst+5; i++ {
		if err := send(t, p, LabelControl, `{"type":"client_event","event":"page_hidden"}`); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != ClientEventBurst {
		t.Errorf("%d passed to the hook (want %d)", len(got), ClientEventBurst)
	}
	if n := len(sink.sent()); n != 0 {
		t.Errorf("%d messages were sent to the helper", n)
	}
}

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Exception reports are logged with a rate limit, and nothing is sent to the helper
func TestClientErrorLoggedWithRateLimit(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	logs := &logBuf{}
	p.log = slog.New(slog.NewTextHandler(logs, nil))
	for range ClientErrorBurst + 3 {
		if err := send(t, p, LabelControl, `{"type":"client_error","where":"setPointerCapture","name":"NotFoundError"}`); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "exception in client input handling"); n != ClientErrorBurst {
		t.Fatalf("expected at most %d log lines: %d\n%s", ClientErrorBurst, n, logs)
	}
	if !strings.Contains(logs.String(), "where=setPointerCapture name=NotFoundError") {
		t.Fatalf("location and name missing: %s", logs)
	}
	if len(rec.sent()) != 0 {
		t.Fatalf("must not send to the helper: %v", rec.sent())
	}
	if p.errorRL.Dropped() != 3 {
		t.Fatalf("excess reports should be counted: %d", p.errorRL.Dropped())
	}
}

// The input path is logged only with -debug. Key and character content is never logged
func TestInputSrcLoggedOnlyInDebug(t *testing.T) {
	for _, debug := range []bool{false, true} {
		p := testPeer(&recSink{}, InputRate)
		logs := &logBuf{}
		level := slog.LevelInfo
		if debug {
			level = slog.LevelDebug
		}
		p.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level}))
		// Japanese text on purpose: it must not appear in the log
		if err := send(t, p, LabelInput, `{"seq":1,"t":"text","text":"秘密の文字","src":"compositionend"}`); err != nil {
			t.Fatal(err)
		}
		if err := send(t, p, LabelInput, `{"seq":2,"t":"key","code":"KeyQ","down":true,"src":"keydown"}`); err != nil {
			t.Fatal(err)
		}
		out := logs.String()
		if debug != strings.Contains(out, "src=compositionend") || debug != strings.Contains(out, `t="key down" src=keydown`) {
			t.Fatalf("debug=%v: %s", debug, out)
		}
		if strings.Contains(out, "秘密の文字") || strings.Contains(out, "KeyQ") {
			t.Fatalf("input content must not be logged: %s", out)
		}
	}
}

// Input counts: counted per path, with character counts added for text paths. No content is kept (InputCounts
// has only numbers)
func TestInputCounts(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, 1000)
	method := ipc.TextMethodIBus
	p.hooks.TextMethod = func() string { return method }
	logs := &logBuf{}
	p.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	seq := 0
	in := func(body string) {
		t.Helper()
		seq++
		if err := send(t, p, LabelInput, `{"seq":`+strconv.Itoa(seq)+`,`+body+`}`); err != nil {
			t.Fatal(err)
		}
	}
	// Ordinary keys: only key-downs are counted (KeyA twice, Shift once)
	in(`"t":"key","code":"ShiftLeft","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
	in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
	in(`"t":"key","code":"ShiftLeft","down":false,"src":"keyup"`)
	// Key-input field: two sends (first Shift, P, a, 1, Enter; second x, Enter).
	// Only the number of sends is counted (the first key's src is keyfield.start). Keys and characters are not counted
	for _, send := range [][]string{{"ShiftLeft", "KeyP", "KeyA", "Digit1", "Enter"}, {"KeyX", "Enter"}} {
		for i, c := range send {
			src := "keyfield"
			if i == 0 {
				src = "keyfield.start"
			}
			in(`"t":"key","code":"` + c + `","down":true,"src":"` + src + `"`)
			in(`"t":"key","code":"` + c + `","down":false,"src":"keyfield"`)
		}
	}
	// Committed text: 2 via IBus (4 characters and 1 character), 1 via the clipboard (3 characters).
	// Japanese (multi-byte) text on purpose, to check that characters, not bytes, are counted
	in(`"t":"text","text":"秘密の文","src":"compositionend"`)
	in(`"t":"text","text":"x"`)
	method = ipc.TextMethodClipboard
	in(`"t":"text","text":"あいう"`)
	method = ""
	in(`"t":"text","text":"zz"`)
	// Buttons: press left -> press left and right (only right is new) -> release -> press left = 3 presses. 2 wheel events
	in(`"t":"button","x":0.5,"y":0.5,"b":1`)
	in(`"t":"button","x":0.5,"y":0.5,"b":3`)
	in(`"t":"button","x":0.5,"y":0.5,"b":0`)
	in(`"t":"button","x":0.5,"y":0.5,"b":1`)
	in(`"t":"button","x":0.5,"y":0.5,"b":0`)
	in(`"t":"wheel","x":0.5,"y":0.5,"dy":120`)
	in(`"t":"wheel","x":0.5,"y":0.5,"dx":-40`)
	// release_all and motion are not counted
	in(`"t":"release_all"`)
	if err := send(t, p, LabelMotion, `{"x":0.1,"y":0.2}`); err != nil {
		t.Fatal(err)
	}
	want := InputCounts{Keys: 3, KeyFieldSends: 2, TextIBus: 2, TextIBusChars: 5, TextClipboard: 1, TextClipboardChar: 3,
		TextUnknown: 1, TextUnknownChars: 2, Buttons: 3, Wheels: 2}
	if got := p.InputCounts(); got != want {
		t.Fatalf("counts\n got  %+v\n want %+v", got, want)
	}
	// The key-input field path is not written even to the -debug log
	if strings.Contains(logs.String(), "keyfield") || strings.Contains(logs.String(), "秘密") {
		t.Fatalf("must not be logged: %s", logs.String())
	}
	// The form written to the audit log (JSON) contains nothing but numbers
	b, err := json.Marshal(p.InputCounts())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"秘密", "あいう", "KeyP", "Digit1", "zz", "keyfield_keys", "keyfield_chars"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("contains content or key-input field counts: %s", b)
		}
	}
	// For the key-input field only the number of sends (the only JSON name starting with keyfield is keyfield_sends)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		if strings.HasPrefix(k, "keyfield") && k != "keyfield_sends" {
			t.Fatalf("has key-input field %s: %s", k, b)
		}
	}
}

// Input that could not be sent to the helper is not counted
func TestInputCountsOnlySent(t *testing.T) {
	p := testPeer(failSink{}, 1000)
	_ = send(t, p, LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true}`)
	_ = send(t, p, LabelInput, `{"seq":2,"t":"text","text":"abc"}`)
	if got := p.InputCounts(); got != (InputCounts{}) {
		t.Fatalf("%+v", got)
	}
}

type failSink struct{}

func (failSink) Send(ipc.Message) error { return errors.New("cannot send") }
func (failSink) RequestKeyframe()       {}

// After Halt nothing from the client is passed on, and what was held is released
func TestHalt(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, InputRate)
	_ = send(t, p, LabelInput, keyMsg(1, "KeyA", true))
	p.Halt()
	p.Halt()
	for i, m := range []string{keyMsg(2, "KeyB", true), `{"seq":3,"t":"text","text":"x"}`, `{"seq":4,"t":"release_all"}`} {
		if err := send(t, p, LabelInput, m); err != nil {
			t.Fatalf("message %d: %v", i, err)
		}
	}
	_ = send(t, p, LabelMotion, `{"x":0.5,"y":0.5}`)
	_ = send(t, p, LabelControl, `{"type":"set_cursor_mode","mode":"client"}`)
	if got := codes(sink.sent()); !slices.Equal(got, []string{"KeyA:down", ipc.CtrlReleaseAll}) {
		t.Fatalf("passed on: %v", got)
	}
}

// release_all requests without any input in between are limited; after input they always pass
func TestReleaseAllRate(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, InputRate)
	seq := 0
	next := func() int { seq++; return seq }
	for range ReleaseBurst + 50 {
		_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"release_all"}`)
	}
	if n := len(sink.sent()); n != ReleaseBurst {
		t.Fatalf("%d passed on, want %d", n, ReleaseBurst)
	}
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyA", true))
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"release_all"}`)
	if got := codes(sink.sent()[ReleaseBurst:]); !slices.Equal(got, []string{"KeyA:down", ipc.CtrlReleaseAll}) {
		t.Fatalf("after input: %v", got)
	}
}

// Errors, which are logged, do not carry strings from the client
func TestErrorsDoNotQuoteTheClient(t *testing.T) {
	const mark = "zq7mark"
	for _, c := range [][2]string{
		{LabelInput, `{"seq":1,"t":"` + mark + `"}`},
		{LabelInput, `{"seq":1,"` + mark + `":1}`},
		{LabelInput, `{"seq":1,"t":"key","code":"` + mark + ` !","down":true}`},
		{LabelInput, `{"seq":"` + mark + `"}`},
		{LabelInput, `{"seq":` + mark + `}`},
		{LabelControl, `{"type":"` + mark + `"}`},
		{LabelControl, `{"type":"set_text_method","method":"` + mark + `"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"` + mark + `"}`},
		{mark, `{}`},
	} {
		_, _, err := ParseClientMessage(c[0], []byte(c[1]))
		if err == nil || strings.Contains(err.Error(), "zq7") {
			t.Errorf("%s %s: %v", c[0], c[1], err)
		}
	}
}

// Time of last input (for the idle disconnect decision): advanced by motion and input messages, not by control,
// client_event, release_all or unparseable messages
func TestLastInput(t *testing.T) {
	p := testPeer(nopSink{}, InputRate)
	base := time.Now().Add(-time.Hour)
	p.lastInput.Store(&base)
	notMoved := func(what string) {
		t.Helper()
		if !p.LastInput().Equal(base) {
			t.Fatalf("%s advanced the last input time", what)
		}
	}
	_ = send(t, p, LabelControl, `{"type":"keyframe_request"}`)
	notMoved("keyframe_request")
	_ = send(t, p, LabelControl, `{"type":"client_event","event":"page_visible"}`)
	notMoved("client_event")
	_ = send(t, p, LabelInput, `{"seq":1,"t":"release_all"}`)
	notMoved("release_all")
	_ = send(t, p, LabelMotion, `not json`)
	notMoved("an unparseable message")

	_ = send(t, p, LabelMotion, `{"x":0.5,"y":0.5}`)
	if !p.LastInput().After(base) {
		t.Fatal("pointer motion did not advance the last input time")
	}
	if !strings.Contains(p.LastInput().String(), " m=") { // setting the wall clock must not change the idle time
		t.Fatal("the last input time has no monotonic reading")
	}
	p.lastInput.Store(&base)
	_ = send(t, p, LabelInput, keyMsg(2, "KeyA", true))
	if !p.LastInput().After(base) {
		t.Fatal("key input did not advance the last input time")
	}
}
