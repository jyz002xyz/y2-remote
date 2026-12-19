package rtc

import (
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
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
		{LabelMotion, `{"x":0,"y":0,"b":1}`}, // ボタンは input で送る
		{LabelMotion, `{"x":0,"y":0}{}`},
		{LabelMotion, `not json`},
		{LabelInput, `{"t":"key","code":"KeyA","down":true}`},          // seq なし
		{LabelInput, `{"seq":0,"t":"key","code":"KeyA","down":true}`},  // seq 0
		{LabelInput, `{"seq":-1,"t":"key","code":"KeyA","down":true}`}, // 負
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA"}`},              // down なし
		{LabelInput, `{"seq":1,"t":"key","code":"<script>","down":true}`},
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true,"mods":128}`},
		{LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true,"x":0.5}`}, // 関係のないフィールド
		{LabelInput, `{"seq":1,"t":"button","x":0,"y":0}`},                    // b なし
		{LabelInput, `{"seq":1,"t":"button","x":0,"y":0,"b":64}`},
		{LabelInput, `{"seq":1,"t":"button","x":2,"y":0,"b":1}`},
		{LabelInput, `{"seq":1,"t":"wheel","x":0,"y":0}`}, // 移動量 0
		{LabelInput, `{"seq":1,"t":"wheel","x":0,"y":0,"dy":40000}`},
		{LabelInput, `{"seq":1,"t":"text","text":""}`},
		{LabelInput, `{"seq":1,"t":"text","text":"\u001b[2J"}`},
		{LabelInput, `{"seq":1,"t":"text","text":"` + strings.Repeat("a", ipc.MaxTextBytes+1) + `"}`},
		{LabelInput, `{"seq":1,"t":"release_all","code":"KeyA"}`},
		{LabelInput, `{"seq":1,"t":"pointer","x":0,"y":0}`},
		{LabelControl, `{"type":"video_info","width":640,"height":480,"fps":30}`},
		{LabelControl, `{"type":"ime_reverted"}`}, // ヘルパー → ゲートウェイの通知。クライアントからは送れない
		{LabelControl, `{"type":"input_echo"}`},
		{LabelControl, `{"type":"release_all"}`}, // release_all は input で（入力と順序を揃えるため）
		{LabelControl, `{"type":"set_video","width":1,"height":1,"fps":30}`},
		{LabelControl, `{"type":"set_text_method"}`},                          // method なし
		{LabelControl, `{"type":"set_text_method","method":"xim"}`},           // 未知の方法
		{LabelControl, `{"type":"set_text_method","method":"ibus","fps":30}`}, // 関係のないフィールド
		{LabelControl, `{"type":"set_text_method","method":"ibus","mode":"client"}`},
		{LabelControl, `{"type":"set_cursor_mode"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"software"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"client","method":"ibus"}`},
		{LabelControl, `{"type":"set_cursor_mode","mode":"client","modes":["client"]}`},
		{LabelControl, `{"type":"cursor_mode","mode":"client"}`}, // ヘルパー → クライアントの種別
		{LabelControl, `{"type":"keyframe_request","mode":"client"}`},
		{LabelControl, `{"type":"client_event","event":"page_hidden","mode":"client"}`},
		{LabelCursor, `{"id":1,"x":0.5,"y":0.5}`},                               // cursor チャネルはゲートウェイから送るだけ
		{LabelControl, `{"type":"set_text_method","method":"ibus","name":"x"}`}, // 関係のないフィールド
		{LabelControl, `{"type":"set_text_method","method":"ibus","methods":["ibus"]}`},
		{LabelControl, `{"type":"text_method","method":"ibus"}`}, // ヘルパーからの通知はクライアントから送れない
		{LabelControl, `{"type":"keyframe_request","method":"ibus"}`},
		{LabelControl, `{"type":"client_error","where":"x","name":"Y","method":"ibus"}`},
		{"pointer", `{"x":0,"y":0}`}, // v0 のラベル
		{"key", `{"code":"KeyA","down":true}`},
	}
	for _, c := range cases {
		if _, _, err := ParseClientMessage(c.label, []byte(c.data)); err == nil {
			t.Errorf("%s %q は拒否されるはず", c.label, c.data)
		}
	}
}

// 1024 バイトちょうどの TEXT は受理する
func TestParseTextLimit(t *testing.T) {
	data := `{"seq":1,"t":"text","text":"` + strings.Repeat("あ", 341) + `a"}` // 341*3+1 = 1024
	if _, _, err := ParseClientMessage(LabelInput, []byte(data)); err != nil {
		t.Fatal(err)
	}
}

type nopWriter struct{}

func (nopWriter) WriteSample(media.Sample) error { return nil }

// testPeer は PeerConnection なしで入力処理だけを試すピアを作る。
// testPeer のレート制限は止まった時計を使う（遅い環境や -race で、試験の途中にトークンが補充されないように）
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
		channels: map[string]*webrtc.DataChannel{},
		heldKeys: map[string]bool{},
		logAt:    map[string]time.Time{},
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
			s := v.Code + "↑"
			if v.Down {
				s = v.Code + "↓"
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

// 欠番・逆行・重複は破棄して数える。欠番の後は基準を進めて以降を通す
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
		{2, "KeyC", false}, // 重複
		{1, "KeyD", false}, // 逆行
		{5, "KeyE", false}, // 欠番（3, 4 が抜けた）
		{6, "KeyF", true},  // 基準が 5 に進んだので通る
	}
	for _, s := range steps {
		err := send(t, p, LabelInput, keyMsg(s.seq, s.code, true))
		if s.ok != (err == nil) {
			t.Errorf("seq=%d: err=%v", s.seq, err)
		}
		if !s.ok && !errors.Is(err, errSeq) {
			t.Errorf("seq=%d: errSeq のはず: %v", s.seq, err)
		}
	}
	if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"KeyA↓", "KeyB↓", "KeyF↓"}) {
		t.Fatalf("送られたもの: %v", got)
	}
	if st := p.Stats(); st.SeqErrors != 3 {
		t.Fatalf("SeqErrors=%d、3 のはず", st.SeqErrors)
	}
}

// input のレート超過分は破棄して数えるが、押下中のキー・ボタンの解放は通す
func TestInputRateLimitKeepsReleases(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, 4) // バースト 4
	seq := 0
	next := func() int { seq++; return seq }
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyA", true))
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyB", true))
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyC", true))
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":3}`) // ここでバーストを使い切る
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyD", true))                                          // 破棄
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyZ", false))                                         // 押していないキーの解放は制限対象 → 破棄
	_ = send(t, p, LabelInput, keyMsg(next(), "KeyA", false))                                         // 押下中の解放は通す
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":1}`) // ボタンの一部解放も通す
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"button","x":0.5,"y":0.5,"b":5}`) // 新たな押下は破棄
	_ = send(t, p, LabelInput, `{"seq":`+strconv.Itoa(next())+`,"t":"text","text":"x"}`)              // 破棄
	got := codes(rec.sent())
	if !reflect.DeepEqual(got, []string{"KeyA↓", "KeyB↓", "KeyC↓", "BUTTON", "KeyA↑", "BUTTON"}) {
		t.Fatalf("送られたもの: %v", got)
	}
	if st := p.Stats(); st.InputDropped != 4 || st.SeqErrors != 0 {
		t.Fatalf("統計: %+v", st)
	}
}

func TestMotionRateLimit(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	for range MotionRate + 10 {
		_ = send(t, p, LabelMotion, `{"x":0.5,"y":0.5}`)
	}
	if n := len(rec.sent()); n != MotionRate {
		t.Fatalf("通過 %d、%d のはず", n, MotionRate)
	}
	if st := p.Stats(); st.MotionDropped != 10 {
		t.Fatalf("MotionDropped=%d", st.MotionDropped)
	}
}

// release_all：クライアント要求は常に送り、切断時は入力を送っていた場合だけ 1 回送る
func TestReleaseAll(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	var reasons []string
	p.hooks.OnReleaseAll = func(r string) { reasons = append(reasons, r) }

	p.releaseAll("input DataChannel 切断") // 何も送っていなければ送らない
	if len(rec.sent()) != 0 {
		t.Fatal("入力がなければ release_all は不要")
	}
	_ = send(t, p, LabelInput, keyMsg(1, "KeyA", true))
	_ = send(t, p, LabelInput, `{"seq":2,"t":"button","x":0.5,"y":0.5,"b":1}`)
	_ = send(t, p, LabelInput, `{"seq":3,"t":"release_all"}`)
	if len(p.heldKeys) != 0 || p.buttons != 0 {
		t.Fatal("release_all 後は押下状態が空のはず")
	}
	_ = send(t, p, LabelInput, keyMsg(4, "KeyB", true))
	p.releaseAll("input DataChannel 切断")
	p.releaseAll("ピア切断") // 直前に送ったので 2 回目は送らない
	got := codes(rec.sent())
	want := []string{"KeyA↓", "BUTTON", "release_all", "KeyB↓", "release_all"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if !reflect.DeepEqual(reasons, []string{"クライアント要求", "input DataChannel 切断"}) {
		t.Fatalf("理由: %v", reasons)
	}
}

type blockWriter struct{ ch chan struct{} }

func (b blockWriter) WriteSample(media.Sample) error { <-b.ch; return nil }

// 背圧：キューがあふれたら次のキーフレームまで捨て、キーフレームを要求する
func TestVideoQueueBackpressure(t *testing.T) {
	block := blockWriter{make(chan struct{})}
	kf := make(chan struct{}, 10)
	v := newVideoQueue(block, func() { kf <- struct{}{} })
	defer func() { close(block.ch); v.close() }()

	s := media.Sample{Data: []byte{0, 0, 1, 0x65}}
	v.enqueue(s, false) // 接続直後のキーフレーム待ちは破棄数に数えない
	if v.Dropped() != 0 {
		t.Fatal("接続直後の P フレームは数えない")
	}
	v.enqueue(s, true) // 送信ゴルーチンが取り出して詰まる
	for i := 0; i < VideoQueueLen+2; i++ {
		v.enqueue(s, false)
	}
	if v.Dropped() == 0 {
		t.Fatal("あふれた分が数えられていません")
	}
	select {
	case <-kf:
	case <-time.After(time.Second):
		t.Fatal("あふれたときにキーフレームを要求していません")
	}
	d := v.Dropped()
	v.enqueue(s, false) // キーフレームまで捨てる
	if v.Dropped() != d+1 {
		t.Fatal("キーフレーム待ちの P フレームは捨てて数えるはず")
	}
}

func TestFingerprintFormat(t *testing.T) {
	fp := Fingerprint([]byte("x"))
	if len(fp) != 32*3-1 || strings.ToUpper(fp) != fp || strings.Count(fp, ":") != 31 {
		t.Fatalf("書式が SDP の a=fingerprint と違います: %s", fp)
	}
	sdp := "v=0\r\na=fingerprint:sha-256 " + fp + "\r\n"
	if m := fingerprintRE.FindStringSubmatch(sdp); m == nil || m[1] != fp {
		t.Fatalf("SDP から取り出せません: %v", m)
	}
}

// 入力の経路（src）は任意で、書式を限る。IPC には載らない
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
			t.Errorf("src %q は拒否するはず", src)
		}
	}
}

// 例外の報告（client_error）は英数字の名前と場所だけを受け付け、IPC には送らない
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
			t.Errorf("%s は拒否するはず", d)
		}
	}
}

// 出来事の通知（client_event）は決まった名前だけを受け付け、IPC には送らない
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
			t.Errorf("%s は拒否するはず", d)
		}
	}
	if !IsCloseEvent("close_reconnect") || IsCloseEvent("page_hidden") || IsCloseEvent("close_x") {
		t.Error("IsCloseEvent の判定が違います")
	}
}

// 出来事の通知はフックに渡り、ヘルパーには送らない。レート制限（バースト 10）を超えた分は捨てる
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
		t.Errorf("フックに渡った数 %d（期待 %d）", len(got), ClientEventBurst)
	}
	if n := len(sink.sent()); n != 0 {
		t.Errorf("ヘルパーに %d 件送られました", n)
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

// 例外の報告はレート制限つきでログに残り、ヘルパーには何も送らない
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
	if n := strings.Count(logs.String(), "クライアントの入力処理で例外"); n != ClientErrorBurst {
		t.Fatalf("ログは %d 件までのはず: %d\n%s", ClientErrorBurst, n, logs)
	}
	if !strings.Contains(logs.String(), "where=setPointerCapture name=NotFoundError") {
		t.Fatalf("場所と名前がありません: %s", logs)
	}
	if len(rec.sent()) != 0 {
		t.Fatalf("ヘルパーに送ってはいけない: %v", rec.sent())
	}
	if p.errorRL.Dropped() != 3 {
		t.Fatalf("超過分は数えるはず: %d", p.errorRL.Dropped())
	}
}

// 入力の経路は -debug のときだけログに出す。キーや文字の内容は出さない
func TestInputSrcLoggedOnlyInDebug(t *testing.T) {
	for _, debug := range []bool{false, true} {
		p := testPeer(&recSink{}, InputRate)
		logs := &logBuf{}
		level := slog.LevelInfo
		if debug {
			level = slog.LevelDebug
		}
		p.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: level}))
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
			t.Fatalf("入力の内容を出してはいけない: %s", out)
		}
	}
}

// 入力の件数：経路別に数え、文字の経路は文字数も足す。中身は残さない（InputCounts には数だけ）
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
	// 普通のキー：押下だけを数える（KeyA 2 回、Shift 1 回）
	in(`"t":"key","code":"ShiftLeft","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
	in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
	in(`"t":"key","code":"ShiftLeft","down":false,"src":"keyup"`)
	// キー入力として送る欄：2 回送信する（1 回目は Shift・P・a・1・Enter、2 回目は x・Enter）。
	// 数えるのは送信の回数だけ（最初のキーの src が keyfield.start）。キーの件数と文字数は数えない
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
	// 確定文字列：IBus で 2 件（4 文字・1 文字）、クリップボードで 1 件（3 文字）
	in(`"t":"text","text":"秘密の文","src":"compositionend"`)
	in(`"t":"text","text":"x"`)
	method = ipc.TextMethodClipboard
	in(`"t":"text","text":"あいう"`)
	method = ""
	in(`"t":"text","text":"zz"`)
	// ボタン：左を押す→左と右を押す（右だけ新しい）→離す→左を押す ＝ 押下 3 回。ホイール 2 件
	in(`"t":"button","x":0.5,"y":0.5,"b":1`)
	in(`"t":"button","x":0.5,"y":0.5,"b":3`)
	in(`"t":"button","x":0.5,"y":0.5,"b":0`)
	in(`"t":"button","x":0.5,"y":0.5,"b":1`)
	in(`"t":"button","x":0.5,"y":0.5,"b":0`)
	in(`"t":"wheel","x":0.5,"y":0.5,"dy":120`)
	in(`"t":"wheel","x":0.5,"y":0.5,"dx":-40`)
	// release_all と移動は数えない
	in(`"t":"release_all"`)
	if err := send(t, p, LabelMotion, `{"x":0.1,"y":0.2}`); err != nil {
		t.Fatal(err)
	}
	want := InputCounts{Keys: 3, KeyFieldSends: 2, TextIBus: 2, TextIBusChars: 5, TextClipboard: 1, TextClipboardChar: 3,
		TextUnknown: 1, TextUnknownChars: 2, Buttons: 3, Wheels: 2}
	if got := p.InputCounts(); got != want {
		t.Fatalf("件数\n got  %+v\n want %+v", got, want)
	}
	// キー入力として送る欄の経路は、-debug のログにも出さない
	if strings.Contains(logs.String(), "keyfield") || strings.Contains(logs.String(), "秘密") {
		t.Fatalf("ログに出してはいけない: %s", logs.String())
	}
	// 監査ログに書く形（JSON）には、数のほかは何も入らない
	b, err := json.Marshal(p.InputCounts())
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"秘密", "あいう", "KeyP", "Digit1", "zz", "keyfield_keys", "keyfield_chars"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("中身・鍵入力の件数が入っている: %s", b)
		}
	}
	// 鍵入力の欄は送信の回数だけ（JSON の keyfield で始まる名前は keyfield_sends だけ）
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for k := range m {
		if strings.HasPrefix(k, "keyfield") && k != "keyfield_sends" {
			t.Fatalf("鍵入力の欄 %s がある: %s", k, b)
		}
	}
}

// ヘルパーへ送れなかった入力は数えない
func TestInputCountsOnlySent(t *testing.T) {
	p := testPeer(failSink{}, 1000)
	_ = send(t, p, LabelInput, `{"seq":1,"t":"key","code":"KeyA","down":true}`)
	_ = send(t, p, LabelInput, `{"seq":2,"t":"text","text":"abc"}`)
	if got := p.InputCounts(); got != (InputCounts{}) {
		t.Fatalf("%+v", got)
	}
}

type failSink struct{}

func (failSink) Send(ipc.Message) error { return errors.New("送れない") }
func (failSink) RequestKeyframe()       {}

// 最後の入力の時刻（無操作の切断の判断用）：motion と input のメッセージで進み、control・client_event・release_all・
// 解釈できないメッセージでは進まない
func TestLastInput(t *testing.T) {
	p := testPeer(nopSink{}, InputRate)
	base := time.Now().Add(-time.Hour)
	p.lastInput.Store(base.UnixNano())
	notMoved := func(what string) {
		t.Helper()
		if !p.LastInput().Equal(base) {
			t.Fatalf("%s で最後の入力の時刻が進みました", what)
		}
	}
	_ = send(t, p, LabelControl, `{"type":"keyframe_request"}`)
	notMoved("keyframe_request")
	_ = send(t, p, LabelControl, `{"type":"client_event","event":"page_visible"}`)
	notMoved("client_event")
	_ = send(t, p, LabelInput, `{"seq":1,"t":"release_all"}`)
	notMoved("release_all")
	_ = send(t, p, LabelMotion, `not json`)
	notMoved("解釈できないメッセージ")

	_ = send(t, p, LabelMotion, `{"x":0.5,"y":0.5}`)
	if !p.LastInput().After(base) {
		t.Fatal("ポインタの移動で最後の入力の時刻が進みません")
	}
	p.lastInput.Store(base.UnixNano())
	_ = send(t, p, LabelInput, keyMsg(2, "KeyA", true))
	if !p.LastInput().After(base) {
		t.Fatal("キー入力で最後の入力の時刻が進みません")
	}
}
