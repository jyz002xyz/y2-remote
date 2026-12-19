package ipc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func frame(t MsgType, payload []byte) []byte {
	b := make([]byte, HeaderSize, HeaderSize+len(payload))
	binary.BigEndian.PutUint32(b, uint32(1+len(payload)))
	b[4] = byte(t)
	return append(b, payload...)
}

func validMessages() []Message {
	return []Message{
		&Hello{Version: 1, Role: RoleHelper, Platform: PlatformMock, Capabilities: []string{CapTextInput, CapInputEcho}},
		&Hello{Version: 1, Role: RoleGateway},
		&VideoFrame{PTSMicros: 1234567, Keyframe: true, Data: []byte{0, 0, 0, 1, 0x67, 1, 2, 3}},
		&VideoFrame{PTSMicros: math.MaxUint64, Data: []byte{0, 0, 1, 0x41}},
		&Motion{X: 0, Y: 1},
		&Motion{X: 0.5, Y: 0.25},
		&Button{Seq: Seq{1}, X: 0.1, Y: 0.9, Buttons: ButtonLeft | ButtonForward},
		&Button{Seq: Seq{2}, X: 1, Y: 0},
		&Wheel{Seq: Seq{3}, X: 0.5, Y: 0.5, DX: -120, DY: 240},
		&Key{Seq: Seq{4}, Code: "KeyA", Down: true, Mods: ModShift | ModMeta},
		&Key{Seq: Seq{math.MaxUint64}, Code: "NumpadEnter"},
		&Text{Seq: Seq{6}, Text: "こんにちは\n世界\t🙂"},
		&Control{Kind: CtrlReleaseAll},
		&Control{Kind: CtrlCaptureStart},
		&Control{Kind: CtrlCaptureStop},
		&Control{Kind: CtrlIMEReverted},
		&Control{Kind: CtrlSetTextMethod, Method: TextMethodClipboard},
		&Control{Kind: CtrlTextMethod, Method: TextMethodIBus, Methods: []string{TextMethodIBus, TextMethodClipboard}},
		&Control{Kind: CtrlTextMethod, Method: TextMethodClipboard, Methods: []string{TextMethodClipboard}},
		&Control{Kind: CtrlScrollPref, Natural: new(bool)},
		&Control{Kind: CtrlScrollPref, Natural: func() *bool { b := true; return &b }()},
		&Control{Kind: CtrlKeyframeRequest},
		&Control{Kind: CtrlSetVideo, Width: 1920, Height: 1080, FPS: 60},
		&Control{Kind: CtrlVideoInfo, Width: 1280, Height: 720, FPS: 30},
		&Control{Kind: CtrlVideoInfo, Width: 1536, Height: 960, FPS: 30, Encoder: "vah264lpenc"},
		&Control{Kind: CtrlInputEcho, Text: "KEY KeyA down"},
		&Control{Kind: CtrlSetCursorMode, Mode: CursorModeEmbedded},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient, CursorModeEmbedded}},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeEmbedded, Modes: []string{CursorModeEmbedded}},
		testShape(24, 24),
		&CursorShape{ID: math.MaxUint32, Width: MaxCursorSize, Height: 1, HotX: MaxCursorSize, HotY: 1, DispW: 1, DispH: 1, PNG: fakePNG(MaxCursorSize, 1, MaxCursorPNG)},
		&CursorState{Visible: true, ID: 0xa294cad2, X: 0.25, Y: 1},
		&CursorState{Visible: true, HostMoved: true, ID: 1, X: 0, Y: 0},
		&CursorState{X: 0.5, Y: 0.5},
	}
}

// fakePNG は署名と IHDR の大きさだけが正しい n バイトの「PNG」（ipc は画素を読まないので、試験にはこれで足りる）。
func fakePNG(w, h uint32, n int) []byte {
	b := make([]byte, n)
	copy(b, pngSignature)
	binary.BigEndian.PutUint32(b[8:], 13)
	copy(b[12:], "IHDR")
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	return b
}

func testShape(w, h uint16) *CursorShape {
	return &CursorShape{ID: 7, Width: w, Height: h, HotX: 4, HotY: 4, DispW: 24.0 / 1280, DispH: 24.0 / 720, PNG: fakePNG(uint32(w), uint32(h), 100)}
}

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	msgs := validMessages()
	for _, m := range msgs {
		if err := WriteMessage(&buf, m); err != nil {
			t.Fatalf("%T: %v", m, err)
		}
	}
	rd := NewReader(&buf)
	for _, want := range msgs {
		got, err := rd.ReadMessage()
		if err != nil {
			t.Fatalf("%T: %v", want, err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("往復で変化しました: got %#v want %#v", got, want)
		}
	}
	if _, err := rd.ReadMessage(); err != io.EOF {
		t.Fatalf("末尾は io.EOF のはず: %v", err)
	}
}

func TestEncodeLayout(t *testing.T) {
	b, err := Encode(&Key{Seq: Seq{0x0102}, Code: "KeyZ", Down: true, Mods: ModCtrl})
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0, 0, 0, 16, byte(TypeKey), 0, 0, 0, 0, 0, 0, 1, 2, 1, ModCtrl, 4, 'K', 'e', 'y', 'Z'}
	if !bytes.Equal(b, want) {
		t.Fatalf("got % x want % x", b, want)
	}
	b, err = Encode(&Button{Seq: Seq{7}, X: 1, Y: 0, Buttons: ButtonRight})
	if err != nil {
		t.Fatal(err)
	}
	want = []byte{0, 0, 0, 18, byte(TypeButton), 0, 0, 0, 0, 0, 0, 0, 7, 0x3f, 0x80, 0, 0, 0, 0, 0, 0, ButtonRight}
	if !bytes.Equal(b, want) {
		t.Fatalf("BUTTON: got % x want % x", b, want)
	}
}

func TestEncodeRejectsInvalid(t *testing.T) {
	bad := []Message{
		&Motion{X: 1.5},
		&Motion{X: float32(math.NaN())},
		&Button{Seq: Seq{1}, X: -0.1},
		&Button{Seq: Seq{1}, Buttons: 0x20},
		&Button{X: 0.5, Y: 0.5}, // 通し番号 0
		&Wheel{Seq: Seq{1}},     // 移動量 0
		&Key{Seq: Seq{1}, Code: ""},
		&Key{Seq: Seq{1}, Code: "key a"},
		&Key{Code: "KeyA"}, // 通し番号 0
		&Text{Seq: Seq{1}},
		&Text{Seq: Seq{1}, Text: strings.Repeat("a", MaxTextBytes+1)},
		&Control{Kind: CtrlReleaseAll, Text: "x"},
		&Control{Kind: "reboot"},
		&Control{Kind: CtrlSetVideo, Width: 640, Height: 480, FPS: 30, Encoder: "x264enc"},
		&Control{Kind: CtrlVideoInfo, Width: 640, Height: 480, FPS: 30, Encoder: "X264"},
		&Control{Kind: CtrlKeyframeRequest, Encoder: "x264enc"},
		&Control{Kind: CtrlInputEcho, Text: "a", Encoder: "x264enc"},
		&VideoFrame{Data: []byte{1, 2, 3}},
		&Hello{Role: RoleHelper, Platform: "windows"},
		// カーソル（2026-12-15 追加）
		&Control{Kind: CtrlSetCursorMode, Mode: "software"},
		&Control{Kind: CtrlSetCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient}},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeEmbedded}},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient, CursorModeClient}},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient}, Width: 640},
		&Control{Kind: CtrlReleaseAll, Mode: CursorModeClient},
		&Control{Kind: CtrlTextMethod, Method: TextMethodIBus, Methods: []string{TextMethodIBus}, Mode: CursorModeClient},
		func() Message { s := testShape(24, 24); s.ID = 0; return s }(),
		func() Message { s := testShape(24, 24); s.Width = 0; return s }(),
		func() Message { s := testShape(MaxCursorSize+1, 24); return s }(),
		func() Message { s := testShape(24, 24); s.HotX = 25; return s }(),
		func() Message { s := testShape(24, 24); s.DispW = 0; return s }(),
		func() Message { s := testShape(24, 24); s.DispH = 1.5; return s }(),
		func() Message { s := testShape(24, 24); s.DispW = float32(math.NaN()); return s }(),
		func() Message { s := testShape(24, 24); s.PNG = fakePNG(24, 24, MaxCursorPNG+1); return s }(),
		func() Message { s := testShape(24, 24); s.PNG = fakePNG(24, 25, 100); return s }(),
		func() Message { s := testShape(24, 24); s.PNG = s.PNG[:23]; return s }(),
		func() Message { s := testShape(24, 24); s.PNG[0] = 0; return s }(),
		func() Message { s := testShape(24, 24); copy(s.PNG[12:], "IDAT"); return s }(),
		&CursorState{Visible: true, X: 0.5, Y: 0.5},         // 表示なのに id 0
		&CursorState{ID: 3, X: 0.5, Y: 0.5},                 // 非表示なのに id
		&CursorState{Visible: true, ID: 3, X: 1.01, Y: 0.5}, // 範囲外
		&CursorState{Visible: true, ID: 3, X: float32(math.NaN())},
	}
	for _, m := range bad {
		if _, err := Encode(m); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%#v: ErrInvalidPayload のはずが %v", m, err)
		}
	}
}

func TestReadRejects(t *testing.T) {
	tooLong := make([]byte, HeaderSize)
	binary.BigEndian.PutUint32(tooLong, MaxFrameLength+1)
	tooLong[4] = byte(TypeVideoFrame)

	maxLen := make([]byte, HeaderSize)
	binary.BigEndian.PutUint32(maxLen, MaxFrameLength)
	maxLen[4] = byte(TypeVideoFrame)

	cases := []struct {
		name string
		in   []byte
		want error
	}{
		{"長さ超過", tooLong, ErrFrameTooLarge},
		{"長さ0", []byte{0, 0, 0, 0, 1}, ErrEmptyFrame},
		{"未知type", frame(0x7f, []byte{1}), ErrUnknownType},
		{"type0", frame(0x00, nil), ErrUnknownType},
		{"ヘッダ途中で切断", []byte{0, 0, 0}, io.ErrUnexpectedEOF},
		{"payload途中で切断", frame(TypeText, append(seq1(), "abcdef"...))[:12], io.ErrUnexpectedEOF},
		{"未知type(0x0b)", frame(0x0b, []byte{1}), ErrUnknownType},
		{"最大長宣言で途中切断", append(maxLen, 0, 0, 0), io.ErrUnexpectedEOF},
		{"v0のPOINTER長(13)", frame(TypeMotion, make([]byte, 13)), ErrInvalidPayload},
		{"MOTION範囲外", frame(TypeMotion, mustPayload(t, &Motion{X: 0.5, Y: 0.5}, func(b []byte) { b[0] = 0x40 })), ErrInvalidPayload},
		{"BUTTON長さ不正", frame(TypeButton, make([]byte, 16)), ErrInvalidPayload},
		{"BUTTON未定義ボタン", frame(TypeButton, mustPayload(t, &Button{Seq: Seq{1}}, func(b []byte) { b[16] = 0x80 })), ErrInvalidPayload},
		{"BUTTON通し番号0", frame(TypeButton, mustPayload(t, &Button{Seq: Seq{1}}, func(b []byte) { b[7] = 0 })), ErrInvalidPayload},
		{"WHEEL移動量0", frame(TypeWheel, mustPayload(t, &Wheel{Seq: Seq{1}, DX: 1}, func(b []byte) { b[17] = 0 })), ErrInvalidPayload},
		{"KEY短すぎ", frame(TypeKey, []byte{0, 0, 0, 0, 0, 0, 0, 1, 1, 0}), ErrInvalidPayload},
		{"KEY長さ不一致", frame(TypeKey, append(seq1(), 1, 0, 9, 'K', 'e', 'y')), ErrInvalidPayload},
		{"KEY未定義フラグ", frame(TypeKey, append(seq1(), 3, 0, 4, 'K', 'e', 'y', 'A')), ErrInvalidPayload},
		{"v0形式のKEY", frame(TypeKey, []byte{1, 0, 4, 'K', 'e', 'y', 'A'}), ErrInvalidPayload},
		{"TEXT不正UTF8", frame(TypeText, append(seq1(), 0xff, 0xfe)), ErrInvalidPayload},
		{"TEXT制御文字", frame(TypeText, append(seq1(), []byte("a\x1bb")...)), ErrInvalidPayload},
		{"TEXT空", frame(TypeText, seq1()), ErrInvalidPayload},
		{"TEXT通し番号なし", frame(TypeText, []byte("abc")), ErrInvalidPayload},
		{"TEXT上限超過", frame(TypeText, append(seq1(), bytes.Repeat([]byte("a"), MaxTextBytes+1)...)), ErrInvalidPayload},
		{"CONTROL release_all余分", frame(TypeControl, []byte(`{"type":"release_all","width":1}`)), ErrInvalidPayload},
		{"CONTROL capture_start余分", frame(TypeControl, []byte(`{"type":"capture_start","encoder":"x264enc"}`)), ErrInvalidPayload},
		{"CONTROL capture_stop余分", frame(TypeControl, []byte(`{"type":"capture_stop","fps":30}`)), ErrInvalidPayload},
		{"CONTROL set_text_method未知", frame(TypeControl, []byte(`{"type":"set_text_method","method":"xim"}`)), ErrInvalidPayload},
		{"CONTROL set_text_methodなし", frame(TypeControl, []byte(`{"type":"set_text_method"}`)), ErrInvalidPayload},
		{"CONTROL set_text_method+methods", frame(TypeControl, []byte(`{"type":"set_text_method","method":"ibus","methods":["ibus"]}`)), ErrInvalidPayload},
		{"CONTROL set_text_method余分", frame(TypeControl, []byte(`{"type":"set_text_method","method":"ibus","text":"x"}`)), ErrInvalidPayload},
		{"CONTROL text_method一覧なし", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus"}`)), ErrInvalidPayload},
		{"CONTROL text_method一覧に含まれない", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["clipboard"]}`)), ErrInvalidPayload},
		{"CONTROL scroll_pref natural なし", frame(TypeControl, []byte(`{"type":"scroll_pref"}`)), ErrInvalidPayload},
		{"CONTROL scroll_pref 余分", frame(TypeControl, []byte(`{"type":"scroll_pref","natural":true,"text":"x"}`)), ErrInvalidPayload},
		{"CONTROL scroll_pref 以外に natural", frame(TypeControl, []byte(`{"type":"keyframe_request","natural":false}`)), ErrInvalidPayload},
		{"CONTROL text_method重複", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["ibus","ibus"]}`)), ErrInvalidPayload},
		{"CONTROL text_method未知", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["ibus","x"]}`)), ErrInvalidPayload},
		{"CONTROL release_all+method", frame(TypeControl, []byte(`{"type":"release_all","method":"ibus"}`)), ErrInvalidPayload},
		{"CONTROL video_info+methods", frame(TypeControl, []byte(`{"type":"video_info","width":640,"height":480,"fps":30,"methods":["ibus"]}`)), ErrInvalidPayload},
		{"VIDEOスタートコードなし", frame(TypeVideoFrame, append(make([]byte, 9), 0x65)), ErrInvalidPayload},
		{"VIDEO未定義フラグ", frame(TypeVideoFrame, append(append(make([]byte, 8), 0x02), 0, 0, 1, 0x65)), ErrInvalidPayload},
		{"CONTROL未知種別", frame(TypeControl, []byte(`{"type":"shutdown"}`)), ErrInvalidPayload},
		{"CONTROL未知フィールド", frame(TypeControl, []byte(`{"type":"keyframe_request","x":1}`)), ErrInvalidPayload},
		{"CONTROL末尾ゴミ", frame(TypeControl, []byte(`{"type":"keyframe_request"}{}`)), ErrInvalidPayload},
		{"CONTROL解像度不正", frame(TypeControl, []byte(`{"type":"set_video","width":99999,"height":720,"fps":30}`)), ErrInvalidPayload},
		{"HELLO version欠落", frame(TypeHello, []byte(`{"role":"helper","platform":"mock"}`)), ErrInvalidPayload},
		{"HELLO capability書式", frame(TypeHello, []byte(`{"version":1,"role":"helper","platform":"mock","capabilities":["A B"]}`)), ErrInvalidPayload},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewReader(bytes.NewReader(c.in)).ReadMessage()
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v want %v", err, c.want)
			}
		})
	}
}

// 長さ超過は payload を読む前（巨大な確保の前）に検出されること
func TestTooLargeDetectedBeforeRead(t *testing.T) {
	hdr := make([]byte, HeaderSize)
	binary.BigEndian.PutUint32(hdr, math.MaxUint32)
	hdr[4] = byte(TypeVideoFrame)
	r := &countingReader{r: io.MultiReader(bytes.NewReader(hdr), neverEnding{})}
	if _, err := NewReader(r).ReadMessage(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatal(err)
	}
	if r.n != HeaderSize {
		t.Fatalf("ヘッダ以降を読んでいます (%d bytes)", r.n)
	}
}

func seq1() []byte { return []byte{0, 0, 0, 0, 0, 0, 0, 1} }

func mustPayload(t *testing.T, m Message, mutate func([]byte)) []byte {
	t.Helper()
	b, err := m.appendPayload(nil)
	if err != nil {
		t.Fatal(err)
	}
	mutate(b)
	return b
}

type countingReader struct {
	r io.Reader
	n int
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

type neverEnding struct{}

func (neverEnding) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func TestHandshakeAndDirection(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	type res struct {
		c   *Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := Handshake(b, Hello{Role: RoleHelper, Platform: PlatformMock, Capabilities: []string{CapTextInput}}, time.Second)
		ch <- res{c, err}
	}()
	gw, err := Handshake(a, Hello{Role: RoleGateway}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	helper := r.c
	if gw.Remote().Platform != PlatformMock || !gw.Remote().Has(CapTextInput) {
		t.Fatalf("HELLO が保持されていません: %+v", gw.Remote())
	}

	// gateway が VIDEO_FRAME を送ることはできない
	if err := gw.Send(&VideoFrame{Data: []byte{0, 0, 1, 9}}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("送信側で拒否されるはず: %v", err)
	}
	// helper が video_info 以外の CONTROL を送ることはできない
	if err := helper.Send(&Control{Kind: CtrlSetVideo, Width: 640, Height: 480, FPS: 30}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("送信側で拒否されるはず: %v", err)
	}

	// helper は release_all・capture_start・capture_stop を送れない（gateway → helper のみ）
	for _, k := range []string{CtrlReleaseAll, CtrlCaptureStart, CtrlCaptureStop} {
		if err := helper.Send(&Control{Kind: k}); !errors.Is(err, ErrWrongDirection) {
			t.Fatalf("%s は送信側で拒否されるはず: %v", k, err)
		}
	}
	// ime_reverted は helper → gateway のみ（2026-12-19 追加）
	if err := gw.Send(&Control{Kind: CtrlIMEReverted}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("gateway の ime_reverted は拒否されるはず: %v", err)
	}
	// set_text_method は gateway → helper、text_method は helper → gateway のみ
	if err := helper.Send(&Control{Kind: CtrlSetTextMethod, Method: TextMethodIBus}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("helper の set_text_method は拒否されるはず: %v", err)
	}
	if err := gw.Send(&Control{Kind: CtrlTextMethod, Method: TextMethodIBus, Methods: []string{TextMethodIBus}}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("gateway の text_method は拒否されるはず: %v", err)
	}
	// カーソルは helper → gateway のみ。set_cursor_mode は gateway → helper、cursor_mode は helper → gateway のみ
	for _, m := range []Message{testShape(24, 24), &CursorState{X: 0.5, Y: 0.5},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient}}} {
		if err := gw.Send(m); !errors.Is(err, ErrWrongDirection) {
			t.Fatalf("gateway の %s は拒否されるはず: %v", m.Type(), err)
		}
	}
	if err := helper.Send(&Control{Kind: CtrlSetCursorMode, Mode: CursorModeClient}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("helper の set_cursor_mode は拒否されるはず: %v", err)
	}

	// 入力系メッセージには Send が 1 から通し番号を振る（呼び出し側の値は上書きされる）
	go func() {
		_ = gw.Send(&Key{Seq: Seq{99}, Code: "KeyA", Down: true})
		_ = gw.Send(&Motion{X: 0.5, Y: 0.5}) // MOTION は番号を消費しない
		_ = gw.Send(&Control{Kind: CtrlReleaseAll})
		_ = gw.Send(&Button{X: 0.5, Y: 0.5, Buttons: ButtonLeft})
		_ = gw.Send(&Text{Text: "あ"})
	}()
	var seqs []uint64
	var kinds []string
	for range 5 {
		m, err := helper.Recv()
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, m.Type().String())
		if sq, ok := m.(Sequenced); ok {
			seqs = append(seqs, sq.SeqNo())
		}
	}
	if !reflect.DeepEqual(seqs, []uint64{1, 2, 3}) {
		t.Fatalf("通し番号が 1,2,3 になっていません: %v (%v)", seqs, kinds)
	}
	if !reflect.DeepEqual(kinds, []string{"KEY", "MOTION", "CONTROL", "BUTTON", "TEXT"}) {
		t.Fatalf("順序が保たれていません: %v", kinds)
	}

	// 送信側チェックを迂回して逆向きのメッセージを流し込むと受信側で拒否される
	go func() { _ = gw.write(&VideoFrame{Data: []byte{0, 0, 1, 9}}) }()
	if _, err := helper.Recv(); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("受信側で拒否されるはず: %v", err)
	}
}

func TestHandshakeVersionMismatch(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		// バージョン 99 の HELLO を直接書く
		_, _ = b.Write(frame(TypeHello, []byte(`{"version":99,"role":"helper","platform":"mock","capabilities":[]}`)))
		_, _ = io.Copy(io.Discard, b)
	}()
	_, err := Handshake(a, Hello{Role: RoleGateway}, time.Second)
	if !errors.Is(err, ErrHandshake) || !strings.Contains(err.Error(), "バージョン") {
		t.Fatalf("バージョン不一致で失敗するはず: %v", err)
	}
}

func TestHandshakeFirstMessageNotHello(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		_, _ = b.Write(frame(TypeText, []byte("hi")))
		_, _ = io.Copy(io.Discard, b)
	}()
	if _, err := Handshake(a, Hello{Role: RoleGateway}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Fatalf("HELLO 以外で失敗するはず: %v", err)
	}
}

func TestHandshakeSameRole(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _, _ = Handshake(b, Hello{Role: RoleGateway}, time.Second) }()
	if _, err := Handshake(a, Hello{Role: RoleGateway}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Fatalf("同じ役割同士は失敗するはず: %v", err)
	}
}

// v0 のヘルパー（version 0）とはハンドシェイクで切断される
func TestHandshakeRejectsV0(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		_, _ = b.Write(frame(TypeHello, []byte(`{"version":0,"role":"helper","platform":"mock","capabilities":[]}`)))
		_, _ = io.Copy(io.Discard, b)
	}()
	if _, err := Handshake(a, Hello{Role: RoleGateway}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Fatalf("v0 とは接続しないはず: %v", err)
	}
}

// 受信側は通し番号の欠番・逆行・重複を ErrSequence として拒否する
func TestRecvRejectsSequenceViolations(t *testing.T) {
	cases := map[string][]uint64{
		"欠番":    {1, 3},
		"逆行":    {1, 2, 1},
		"重複":    {1, 1},
		"2から開始": {2},
	}
	for name, seqs := range cases {
		t.Run(name, func(t *testing.T) {
			gw, helper := pipePair(t)
			go func() {
				for _, n := range seqs {
					// Send は番号を振り直すので、write の手前で直接書く
					b, _ := Encode(&Key{Seq: Seq{n}, Code: "KeyA"})
					_, _ = gw.nc.Write(b)
				}
			}()
			var err error
			for range seqs {
				if _, err = helper.Recv(); err != nil {
					break
				}
			}
			if !errors.Is(err, ErrSequence) {
				t.Fatalf("ErrSequence のはず: %v", err)
			}
		})
	}
}

func pipePair(t *testing.T) (gw, helper *Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	ch := make(chan *Conn, 1)
	go func() {
		c, err := Handshake(b, Hello{Role: RoleHelper, Platform: PlatformMock}, time.Second)
		if err != nil {
			t.Error(err)
		}
		ch <- c
	}()
	gw, err := Handshake(a, Hello{Role: RoleGateway}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return gw, <-ch
}

// ime_reverted（2026-12-19 追加）：helper からは送れ、gateway からは送れない。フィールドは付けられない
func TestIMEReverted(t *testing.T) {
	if err := allowed(RoleHelper, &Control{Kind: CtrlIMEReverted}); err != nil {
		t.Fatalf("helper から送れるはず: %v", err)
	}
	if err := allowed(RoleGateway, &Control{Kind: CtrlIMEReverted}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("gateway からは送れないはず: %v", err)
	}
	if err := (&Control{Kind: CtrlIMEReverted, Text: "x"}).Validate(); err == nil {
		t.Fatal("余分なフィールドは不正のはず")
	}
	if err := (&Control{Kind: CtrlIMEReverted, Method: TextMethodIBus}).Validate(); err == nil {
		t.Fatal("method は不正のはず")
	}
}
