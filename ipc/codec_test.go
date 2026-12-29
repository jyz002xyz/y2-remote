package ipc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"os"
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
		&Hello{Version: 1, Role: RoleHelper, Platform: PlatformWindows, Capabilities: []string{CapSecureDesktop}},
		&Hello{Version: 1, Role: RoleHelper, Platform: PlatformLinuxWayland, HostLayout: "jp", HostLayoutFrom: "mru-sources ibus:anthy -> sources xkb:jp"},
		&VideoFrame{PTSMicros: 1234567, Keyframe: true, Data: []byte{0, 0, 0, 1, 0x67, 1, 2, 3}},
		&VideoFrame{PTSMicros: math.MaxUint64, Data: []byte{0, 0, 1, 0x41}},
		&AudioFrame{PTSMicros: 20000, Data: []byte{0xfc, 0xff, 0xfe}},
		&AudioFrame{PTSMicros: math.MaxUint64, Data: make([]byte, MaxAudioData)},
		&Control{Kind: CtrlSetSound, Active: new(true)},
		&Control{Kind: CtrlSetScreen},
		&Control{Kind: CtrlSetScreen, Width: 320, Height: 320},
		&Control{Kind: CtrlSetScreen, Width: 2160, Height: 3840},
		&Control{Kind: CtrlSoundState, Active: new(bool)},
		&Control{Kind: CtrlWatchField, Active: new(true)},
		&Control{Kind: CtrlTextField, Active: new(bool)},
		&Motion{X: 0, Y: 1},
		&Motion{X: 0.5, Y: 0.25},
		&Button{Seq: Seq{1}, X: 0.1, Y: 0.9, Buttons: ButtonLeft | ButtonForward},
		&Button{Seq: Seq{2}, X: 1, Y: 0},
		&Wheel{Seq: Seq{3}, X: 0.5, Y: 0.5, DX: -120, DY: 240},
		&Key{Seq: Seq{4}, Code: "KeyA", Down: true, Mods: ModShift | ModMeta},
		&Key{Seq: Seq{math.MaxUint64}, Code: "NumpadEnter"},
		// Japanese text and an emoji on purpose: TEXT must carry multi-byte UTF-8 unchanged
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
		&Control{Kind: CtrlInputScene, Scene: ScenePassword},
		&Control{Kind: CtrlInputScene, Scene: SceneUnknown},
		&Control{Kind: CtrlSecureInputRefused},
		&Control{Kind: CtrlTextUndelivered},
		&Control{Kind: CtrlHostLayout, Layout: LayoutJP},
		&Control{Kind: CtrlInputCountsRequest},
		&Control{Kind: CtrlDesktop, Active: new(bool)},
		&Control{Kind: CtrlInputBlocked, Active: new(true)},
		&Control{Kind: CtrlInputBlocked, Active: new(bool)},
		&Control{Kind: CtrlElevatedFront, Active: new(true)},
		&Control{Kind: CtrlElevatedFront, Active: new(bool)},
		&Control{Kind: CtrlNoPicture, Reason: NoPicturePermission},
		&Control{Kind: CtrlNoPicture, Reason: NoPictureDisplayOff},
		&Control{Kind: CtrlNoPicture, Reason: NoPictureFailed},
		&Control{Kind: CtrlCaptureClosed, Reason: CaptureClosedExternal},
		&Control{Kind: CtrlCaptureClosed, Reason: CaptureClosedRepeated},
		&Control{Kind: CtrlKeySource, Source: KeySourceKeyField},
		&Control{Kind: CtrlKeySource, Source: KeySourceDirect},
		&Control{Kind: CtrlTextMethod, Method: TextMethodKeyEvent, Methods: []string{TextMethodKeyEvent, TextMethodClipboard}},
		&Control{Kind: CtrlSetTextMethod, Method: TextMethodKeyEvent},
		&Control{Kind: CtrlInputCounts, Counts: &InputCounts{Keys: 3, TextIBus: 1, TextIBusChars: 5, SecureInputSends: 1}},
		&Control{Kind: CtrlInputCounts, Counts: &InputCounts{TextKeyEvent: 2, TextKeyEventChars: 7}},
		&ClipControl{Kind: ClipPolicyKind, Policy: testPolicy()},
		&ClipControl{Kind: ClipPolicyKind, Policy: &ClipPolicy{ToHost: []string{}, ToClient: []string{ClipText},
			MaxText: 1, MaxImage: 1, MaxFile: 1, MaxFiles: 1, MaxTotal: 1, Rate: MinClipRate}},
		&ClipControl{Kind: ClipOffer, ID: 7, ClipKind: ClipText, Items: []ClipItem{{Size: 12}}},
		&ClipControl{Kind: ClipOffer, ID: MaxClipID, ClipKind: ClipFile, Items: []ClipItem{{Size: 0, Name: "empty.txt"}, {Size: 3, Name: "報告書.pdf"}}},
		&ClipControl{Kind: ClipAccept, ID: 7},
		&ClipControl{Kind: ClipReject, ID: 7, Reason: "too_large"},
		&ClipControl{Kind: ClipEnd, ID: 7},
		&ClipControl{Kind: ClipDone, ID: 7},
		&ClipControl{Kind: ClipDone, ID: 8, Names: []string{"a (2).txt"}},
		&ClipControl{Kind: ClipAbort, ID: 7, Reason: "timeout"},
		&ClipControl{Kind: ClipAvailable},
		&ClipControl{Kind: ClipAvailable, Secret: true},
		&ClipControl{Kind: ClipAvailable, ClipKind: ClipImage, Items: []ClipItem{{Size: 1 << 20}}},
		&ClipControl{Kind: ClipFetch, ID: 9, ClipKind: ClipFile},
		&ClipData{ID: 7, Item: 0, Offset: 0, Data: []byte("hello")},
		&ClipData{ID: MaxClipID, Item: MaxClipItems - 1, Offset: MaxClipTotal, Data: make([]byte, MaxClipChunk)},
	}
}

func testPolicy() *ClipPolicy {
	return &ClipPolicy{ToHost: []string{ClipText, ClipImage, ClipFile}, ToClient: []string{ClipText, ClipImage, ClipFile},
		MaxText: 1 << 20, MaxImage: 32 << 20, MaxFile: 256 << 20, MaxFiles: 20, MaxTotal: 1 << 30, Rate: 8 << 20}
}

// fakePNG is an n-byte "PNG" where only the signature and the IHDR size are correct (ipc does not read pixels, so
// this is enough for tests).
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
			t.Errorf("changed in round trip: got %#v want %#v", got, want)
		}
	}
	if _, err := rd.ReadMessage(); err != io.EOF {
		t.Fatalf("end should be io.EOF: %v", err)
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
		&Button{X: 0.5, Y: 0.5}, // sequence number 0
		&Wheel{Seq: Seq{1}},     // zero amount
		&Key{Seq: Seq{1}, Code: ""},
		&Key{Seq: Seq{1}, Code: "key a"},
		&Key{Code: "KeyA"}, // sequence number 0
		&Text{Seq: Seq{1}},
		&Text{Seq: Seq{1}, Text: strings.Repeat("a", MaxTextBytes+1)},
		&Control{Kind: CtrlReleaseAll, Text: "x"},
		&Control{Kind: "reboot"},
		&Control{Kind: CtrlSetVideo, Width: 640, Height: 480, FPS: 30, Encoder: "x264enc"},
		&Control{Kind: CtrlVideoInfo, Width: 640, Height: 480, FPS: 30, Encoder: "X264"},
		&Control{Kind: CtrlKeyframeRequest, Encoder: "x264enc"},
		&Control{Kind: CtrlInputEcho, Text: "a", Encoder: "x264enc"},
		&VideoFrame{Data: []byte{1, 2, 3}},
		&AudioFrame{},
		&AudioFrame{Data: make([]byte, MaxAudioData+1)},
		&Control{Kind: CtrlSetSound},
		&Control{Kind: CtrlSetScreen, Width: 640},
		&Control{Kind: CtrlSetScreen, Height: 640},
		&Control{Kind: CtrlSetScreen, Width: 318, Height: 640},
		&Control{Kind: CtrlSetScreen, Width: 640, Height: 318},
		&Control{Kind: CtrlSetScreen, Width: 641, Height: 640},
		&Control{Kind: CtrlSetScreen, Width: 640, Height: 641},
		&Control{Kind: CtrlSetScreen, Width: 3842, Height: 640},
		&Control{Kind: CtrlSetScreen, Width: 640, Height: 3842},
		&Control{Kind: CtrlSetScreen, Width: 3840, Height: 2162},
		&Control{Kind: CtrlSetScreen, Width: -640, Height: -640},
		&Control{Kind: CtrlSetScreen, Width: 640, Height: 640, FPS: 30},
		&Control{Kind: CtrlSetScreen, Width: 640, Height: 640, Active: new(true)},
		&Control{Kind: CtrlSoundState, Active: new(true), Text: "x"},
		&Control{Kind: CtrlWatchField},
		&Control{Kind: CtrlTextField, Active: new(true), Text: "x"},
		&Hello{Role: RoleHelper, Platform: "win32"},
		&Hello{Role: RoleGateway, HostLayout: "jp"},
		&Hello{Role: RoleHelper, Platform: PlatformMock, HostLayout: "jp\n"},
		&Hello{Role: RoleHelper, Platform: PlatformMock, HostLayoutFrom: strings.Repeat("x", MaxHostLayoutFrom+1)},
		// Cursor (added 2026-12-15)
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
		&CursorState{Visible: true, X: 0.5, Y: 0.5},         // visible but id 0
		&CursorState{ID: 3, X: 0.5, Y: 0.5},                 // hidden but has an id
		&CursorState{Visible: true, ID: 3, X: 1.01, Y: 0.5}, // out of range
		&CursorState{Visible: true, ID: 3, X: float32(math.NaN())},
	}
	for _, m := range bad {
		if _, err := Encode(m); !errors.Is(err, ErrInvalidPayload) {
			t.Errorf("%#v: expected ErrInvalidPayload, got %v", m, err)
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
		{"length too large", tooLong, ErrFrameTooLarge},
		{"length 0", []byte{0, 0, 0, 0, 1}, ErrEmptyFrame},
		{"unknown type", frame(0x7f, []byte{1}), ErrUnknownType},
		{"type 0", frame(0x00, nil), ErrUnknownType},
		{"truncated header", []byte{0, 0, 0}, io.ErrUnexpectedEOF},
		{"truncated payload", frame(TypeText, append(seq1(), "abcdef"...))[:12], io.ErrUnexpectedEOF},
		{"unknown type (0x0e)", frame(0x0e, []byte{1}), ErrUnknownType},
		{"AUDIO without sound", frame(TypeAudioFrame, make([]byte, 8)), ErrInvalidPayload},
		{"AUDIO too short", frame(TypeAudioFrame, []byte{1}), ErrInvalidPayload},
		{"truncated after max length declared", append(maxLen, 0, 0, 0), io.ErrUnexpectedEOF},
		{"v0 POINTER length (13)", frame(TypeMotion, make([]byte, 13)), ErrInvalidPayload},
		{"MOTION out of range", frame(TypeMotion, mustPayload(t, &Motion{X: 0.5, Y: 0.5}, func(b []byte) { b[0] = 0x40 })), ErrInvalidPayload},
		{"BUTTON bad length", frame(TypeButton, make([]byte, 16)), ErrInvalidPayload},
		{"BUTTON undefined button", frame(TypeButton, mustPayload(t, &Button{Seq: Seq{1}}, func(b []byte) { b[16] = 0x80 })), ErrInvalidPayload},
		{"BUTTON sequence 0", frame(TypeButton, mustPayload(t, &Button{Seq: Seq{1}}, func(b []byte) { b[7] = 0 })), ErrInvalidPayload},
		{"WHEEL zero amount", frame(TypeWheel, mustPayload(t, &Wheel{Seq: Seq{1}, DX: 1}, func(b []byte) { b[17] = 0 })), ErrInvalidPayload},
		{"KEY too short", frame(TypeKey, []byte{0, 0, 0, 0, 0, 0, 0, 1, 1, 0}), ErrInvalidPayload},
		{"KEY length mismatch", frame(TypeKey, append(seq1(), 1, 0, 9, 'K', 'e', 'y')), ErrInvalidPayload},
		{"KEY undefined flag", frame(TypeKey, append(seq1(), 3, 0, 4, 'K', 'e', 'y', 'A')), ErrInvalidPayload},
		{"v0-format KEY", frame(TypeKey, []byte{1, 0, 4, 'K', 'e', 'y', 'A'}), ErrInvalidPayload},
		{"TEXT invalid UTF-8", frame(TypeText, append(seq1(), 0xff, 0xfe)), ErrInvalidPayload},
		{"TEXT control character", frame(TypeText, append(seq1(), []byte("a\x1bb")...)), ErrInvalidPayload},
		{"TEXT empty", frame(TypeText, seq1()), ErrInvalidPayload},
		{"TEXT without sequence number", frame(TypeText, []byte("abc")), ErrInvalidPayload},
		{"TEXT over limit", frame(TypeText, append(seq1(), bytes.Repeat([]byte("a"), MaxTextBytes+1)...)), ErrInvalidPayload},
		{"CONTROL release_all extra field", frame(TypeControl, []byte(`{"type":"release_all","width":1}`)), ErrInvalidPayload},
		{"CONTROL capture_start extra field", frame(TypeControl, []byte(`{"type":"capture_start","encoder":"x264enc"}`)), ErrInvalidPayload},
		{"CONTROL capture_stop extra field", frame(TypeControl, []byte(`{"type":"capture_stop","fps":30}`)), ErrInvalidPayload},
		{"CONTROL set_text_method unknown", frame(TypeControl, []byte(`{"type":"set_text_method","method":"xim"}`)), ErrInvalidPayload},
		{"CONTROL set_text_method missing", frame(TypeControl, []byte(`{"type":"set_text_method"}`)), ErrInvalidPayload},
		{"CONTROL set_text_method+methods", frame(TypeControl, []byte(`{"type":"set_text_method","method":"ibus","methods":["ibus"]}`)), ErrInvalidPayload},
		{"CONTROL set_text_method extra field", frame(TypeControl, []byte(`{"type":"set_text_method","method":"ibus","text":"x"}`)), ErrInvalidPayload},
		{"CONTROL text_method without list", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus"}`)), ErrInvalidPayload},
		{"CONTROL text_method not in list", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["clipboard"]}`)), ErrInvalidPayload},
		{"CONTROL scroll_pref without natural", frame(TypeControl, []byte(`{"type":"scroll_pref"}`)), ErrInvalidPayload},
		{"CONTROL scroll_pref extra field", frame(TypeControl, []byte(`{"type":"scroll_pref","natural":true,"text":"x"}`)), ErrInvalidPayload},
		{"CONTROL natural outside scroll_pref", frame(TypeControl, []byte(`{"type":"keyframe_request","natural":false}`)), ErrInvalidPayload},
		{"CONTROL text_method duplicate", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["ibus","ibus"]}`)), ErrInvalidPayload},
		{"CONTROL text_method unknown", frame(TypeControl, []byte(`{"type":"text_method","method":"ibus","methods":["ibus","x"]}`)), ErrInvalidPayload},
		{"CONTROL release_all+method", frame(TypeControl, []byte(`{"type":"release_all","method":"ibus"}`)), ErrInvalidPayload},
		{"CONTROL video_info+methods", frame(TypeControl, []byte(`{"type":"video_info","width":640,"height":480,"fps":30,"methods":["ibus"]}`)), ErrInvalidPayload},
		{"VIDEO without start code", frame(TypeVideoFrame, append(make([]byte, 9), 0x65)), ErrInvalidPayload},
		{"VIDEO undefined flag", frame(TypeVideoFrame, append(append(make([]byte, 8), 0x02), 0, 0, 1, 0x65)), ErrInvalidPayload},
		{"CONTROL unknown kind", frame(TypeControl, []byte(`{"type":"shutdown"}`)), ErrInvalidPayload},
		{"CONTROL unknown field", frame(TypeControl, []byte(`{"type":"keyframe_request","x":1}`)), ErrInvalidPayload},
		{"CONTROL trailing garbage", frame(TypeControl, []byte(`{"type":"keyframe_request"}{}`)), ErrInvalidPayload},
		{"CONTROL invalid resolution", frame(TypeControl, []byte(`{"type":"set_video","width":99999,"height":720,"fps":30}`)), ErrInvalidPayload},
		{"HELLO missing version", frame(TypeHello, []byte(`{"role":"helper","platform":"mock"}`)), ErrInvalidPayload},
		{"HELLO capability format", frame(TypeHello, []byte(`{"version":1,"role":"helper","platform":"mock","capabilities":["A B"]}`)), ErrInvalidPayload},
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

// An oversized length must be detected before reading the payload (before any huge allocation)
func TestTooLargeDetectedBeforeRead(t *testing.T) {
	hdr := make([]byte, HeaderSize)
	binary.BigEndian.PutUint32(hdr, math.MaxUint32)
	hdr[4] = byte(TypeVideoFrame)
	r := &countingReader{r: io.MultiReader(bytes.NewReader(hdr), neverEnding{})}
	if _, err := NewReader(r).ReadMessage(); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatal(err)
	}
	if r.n != HeaderSize {
		t.Fatalf("read past the header (%d bytes)", r.n)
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
		t.Fatalf("HELLO was not kept: %+v", gw.Remote())
	}

	// The gateway cannot send VIDEO_FRAME
	if err := gw.Send(&VideoFrame{Data: []byte{0, 0, 1, 9}}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("should be rejected on the sending side: %v", err)
	}
	// The helper cannot send CONTROL other than video_info
	if err := helper.Send(&Control{Kind: CtrlSetVideo, Width: 640, Height: 480, FPS: 30}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("should be rejected on the sending side: %v", err)
	}

	// The helper cannot send release_all, capture_start or capture_stop (gateway -> helper only)
	for _, k := range []string{CtrlReleaseAll, CtrlCaptureStart, CtrlCaptureStop} {
		if err := helper.Send(&Control{Kind: k}); !errors.Is(err, ErrWrongDirection) {
			t.Fatalf("%s should be rejected on the sending side: %v", k, err)
		}
	}
	// ime_reverted is helper -> gateway only (added 2026-12-19)
	if err := gw.Send(&Control{Kind: CtrlIMEReverted}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("ime_reverted from the gateway should be rejected: %v", err)
	}
	// set_text_method is gateway -> helper only, text_method is helper -> gateway only
	if err := helper.Send(&Control{Kind: CtrlSetTextMethod, Method: TextMethodIBus}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("set_text_method from the helper should be rejected: %v", err)
	}
	if err := gw.Send(&Control{Kind: CtrlTextMethod, Method: TextMethodIBus, Methods: []string{TextMethodIBus}}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("text_method from the gateway should be rejected: %v", err)
	}
	// Cursor messages are helper -> gateway only. set_cursor_mode is gateway -> helper only, cursor_mode is
	// helper -> gateway only
	for _, m := range []Message{testShape(24, 24), &CursorState{X: 0.5, Y: 0.5},
		&Control{Kind: CtrlCursorMode, Mode: CursorModeClient, Modes: []string{CursorModeClient}}} {
		if err := gw.Send(m); !errors.Is(err, ErrWrongDirection) {
			t.Fatalf("%s from the gateway should be rejected: %v", m.Type(), err)
		}
	}
	if err := helper.Send(&Control{Kind: CtrlSetCursorMode, Mode: CursorModeClient}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("set_cursor_mode from the helper should be rejected: %v", err)
	}

	// Send numbers input messages starting at 1 (the caller's value is overwritten)
	go func() {
		_ = gw.Send(&Key{Seq: Seq{99}, Code: "KeyA", Down: true})
		_ = gw.Send(&Motion{X: 0.5, Y: 0.5}) // MOTION does not consume a number
		_ = gw.Send(&Control{Kind: CtrlReleaseAll})
		_ = gw.Send(&Button{X: 0.5, Y: 0.5, Buttons: ButtonLeft})
		_ = gw.Send(&Text{Text: "あ"}) // multi-byte UTF-8 test data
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
		t.Fatalf("sequence numbers are not 1,2,3: %v (%v)", seqs, kinds)
	}
	if !reflect.DeepEqual(kinds, []string{"KEY", "MOTION", "CONTROL", "BUTTON", "TEXT"}) {
		t.Fatalf("order not preserved: %v", kinds)
	}

	// A wrong-direction message injected by bypassing the sender-side check is rejected by the receiver
	go func() { _ = gw.write(&VideoFrame{Data: []byte{0, 0, 1, 9}}) }()
	if _, err := helper.Recv(); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("should be rejected on the receiving side: %v", err)
	}
}

func TestHandshakeVersionMismatch(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		// Write a version-99 HELLO directly
		_, _ = b.Write(frame(TypeHello, []byte(`{"version":99,"role":"helper","platform":"mock","capabilities":[]}`)))
		_, _ = io.Copy(io.Discard, b)
	}()
	_, err := Handshake(a, Hello{Role: RoleGateway}, time.Second)
	if !errors.Is(err, ErrHandshake) || !strings.Contains(err.Error(), "version") {
		t.Fatalf("should fail with a version mismatch: %v", err)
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
		t.Fatalf("should fail on a non-HELLO message: %v", err)
	}
}

func TestHandshakeSameRole(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() { _, _ = Handshake(b, Hello{Role: RoleGateway}, time.Second) }()
	if _, err := Handshake(a, Hello{Role: RoleGateway}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Fatalf("peers with the same role should fail: %v", err)
	}
}

// A v0 helper (version 0) is disconnected during the handshake
func TestHandshakeRejectsV0(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	go func() {
		_, _ = b.Write(frame(TypeHello, []byte(`{"version":0,"role":"helper","platform":"mock","capabilities":[]}`)))
		_, _ = io.Copy(io.Discard, b)
	}()
	if _, err := Handshake(a, Hello{Role: RoleGateway}, time.Second); !errors.Is(err, ErrHandshake) {
		t.Fatalf("should not connect to v0: %v", err)
	}
}

// The receiver rejects sequence gaps, regressions and duplicates with ErrSequence
func TestRecvRejectsSequenceViolations(t *testing.T) {
	cases := map[string][]uint64{
		"gap":           {1, 3},
		"regression":    {1, 2, 1},
		"duplicate":     {1, 1},
		"starts with 2": {2},
	}
	for name, seqs := range cases {
		t.Run(name, func(t *testing.T) {
			gw, helper := pipePair(t)
			go func() {
				for _, n := range seqs {
					// Send renumbers, so write the encoded frame directly instead of going through write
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
				t.Fatalf("expected ErrSequence: %v", err)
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

// A frame that has started must arrive within frameTimeout, wherever it stops; waiting between frames has no limit
func TestFrameTimeout(t *testing.T) {
	b, err := Encode(&Key{Seq: Seq{1}, Code: "KeyA"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, HeaderSize, len(b) - 1} {
		gw, helper := pipePair(t)
		helper.frameTimeout = 50 * time.Millisecond
		go func() { _, _ = gw.nc.Write(b[:n]) }()
		got := make(chan error, 1)
		go func() { _, err := helper.Recv(); got <- err }()
		select {
		case err := <-got:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Errorf("stopped after %d bytes: %v", n, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("stopped after %d bytes: still waiting", n)
		}
	}

	gw, helper := pipePair(t)
	helper.frameTimeout = 50 * time.Millisecond
	go func() {
		for range 3 {
			_ = gw.Send(&Key{Code: "KeyA"})
			time.Sleep(150 * time.Millisecond) // longer than frameTimeout
		}
	}()
	for i := range 3 {
		if _, err := helper.Recv(); err != nil {
			t.Fatalf("message %d after a pause: %v", i, err)
		}
	}
}

// ime_reverted (added 2026-12-19): the helper can send it, the gateway cannot. It takes no fields
func TestIMEReverted(t *testing.T) {
	if err := allowed(RoleHelper, &Control{Kind: CtrlIMEReverted}); err != nil {
		t.Fatalf("should be sendable by the helper: %v", err)
	}
	if err := allowed(RoleGateway, &Control{Kind: CtrlIMEReverted}); !errors.Is(err, ErrWrongDirection) {
		t.Fatalf("should not be sendable by the gateway: %v", err)
	}
	if err := (&Control{Kind: CtrlIMEReverted, Text: "x"}).Validate(); err == nil {
		t.Fatal("extra fields should be invalid")
	}
	if err := (&Control{Kind: CtrlIMEReverted, Method: TextMethodIBus}).Validate(); err == nil {
		t.Fatal("method should be invalid")
	}
}
