package ipc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"unicode/utf8"
)

// Message は IPC で送受信する 1 メッセージ。
type Message interface {
	Type() MsgType
	// Validate は内容が仕様の範囲内かを検証する。送信前と受信後の両方で使う。
	Validate() error
	appendPayload(dst []byte) ([]byte, error)
}

// ---- HELLO ----

// Hello は接続直後に双方が 1 回だけ送るメッセージ（JSON）。
type Hello struct {
	Version      int      `json:"version"`
	Role         string   `json:"role"`
	Platform     string   `json:"platform"`
	Capabilities []string `json:"capabilities"`
}

func (*Hello) Type() MsgType { return TypeHello }

func (h *Hello) Validate() error {
	switch h.Role {
	case RoleGateway:
		if h.Platform != "" {
			return invalid("gateway の HELLO に platform は指定しません")
		}
	case RoleHelper:
		switch h.Platform {
		case PlatformMacOS, PlatformLinuxWayland, PlatformLinuxX11, PlatformMock:
		default:
			return invalid("未知の platform %q", h.Platform)
		}
	default:
		return invalid("未知の role %q", h.Role)
	}
	if len(h.Capabilities) > MaxCapabilities {
		return invalid("capabilities が多すぎます (%d)", len(h.Capabilities))
	}
	for _, c := range h.Capabilities {
		if !isIdent(c, MaxCapabilityLen) {
			return invalid("capability の書式が不正です %q", c)
		}
	}
	return nil
}

// Has は capability を持つかを返す。
func (h Hello) Has(capability string) bool {
	for _, c := range h.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

func (h *Hello) appendPayload(dst []byte) ([]byte, error) {
	return appendJSON(dst, h, MaxHelloPayload)
}

func decodeHello(p []byte) (*Hello, error) {
	if len(p) > MaxHelloPayload {
		return nil, invalid("HELLO が大きすぎます (%d bytes)", len(p))
	}
	var raw struct {
		Version      *int     `json:"version"`
		Role         string   `json:"role"`
		Platform     string   `json:"platform"`
		Capabilities []string `json:"capabilities"`
	}
	if err := strictJSON(p, &raw); err != nil {
		return nil, err
	}
	if raw.Version == nil {
		return nil, invalid("HELLO に version がありません")
	}
	h := &Hello{Version: *raw.Version, Role: raw.Role, Platform: raw.Platform, Capabilities: raw.Capabilities}
	return h, h.Validate()
}

// ---- VIDEO_FRAME ----

// VideoFrame は 1 アクセスユニット分の H.264 Annex-B バイト列。
type VideoFrame struct {
	PTSMicros uint64
	Keyframe  bool
	Data      []byte // Annex-B（スタートコード区切り）
}

const flagKeyframe = 1 << 0

func (*VideoFrame) Type() MsgType { return TypeVideoFrame }

func (v *VideoFrame) Validate() error {
	if !hasStartCode(v.Data) {
		return invalid("VIDEO_FRAME の data が Annex-B スタートコードで始まっていません")
	}
	if 9+len(v.Data)+1 > MaxFrameLength {
		return invalid("VIDEO_FRAME が大きすぎます")
	}
	return nil
}

func (v *VideoFrame) appendPayload(dst []byte) ([]byte, error) {
	dst = binary.BigEndian.AppendUint64(dst, v.PTSMicros)
	var f byte
	if v.Keyframe {
		f |= flagKeyframe
	}
	dst = append(dst, f)
	return append(dst, v.Data...), nil
}

func decodeVideoFrame(p []byte) (*VideoFrame, error) {
	if len(p) < 9 {
		return nil, invalid("VIDEO_FRAME が短すぎます (%d bytes)", len(p))
	}
	f := p[8]
	if f&^flagKeyframe != 0 {
		return nil, invalid("VIDEO_FRAME の未定義フラグが立っています (0x%02x)", f)
	}
	v := &VideoFrame{
		PTSMicros: binary.BigEndian.Uint64(p[:8]),
		Keyframe:  f&flagKeyframe != 0,
		Data:      p[9:],
	}
	return v, v.Validate()
}

func hasStartCode(b []byte) bool {
	return bytes.HasPrefix(b, []byte{0, 0, 1}) || bytes.HasPrefix(b, []byte{0, 0, 0, 1})
}

// ---- 入力の通し番号 ----

// Sequenced は通し番号を持つ入力系メッセージ（BUTTON / WHEEL / KEY / TEXT）。
// 番号は Conn.Send が接続ごとに 1 から振り、Conn.Recv が欠番・逆行を検出する。
type Sequenced interface {
	Message
	SeqNo() uint64
	setSeq(uint64)
}

// Seq は入力系メッセージに埋め込む通し番号。
type Seq struct {
	N uint64
}

func (s *Seq) SeqNo() uint64   { return s.N }
func (s *Seq) setSeq(n uint64) { s.N = n }

func (s *Seq) validateSeq() error {
	if s.N == 0 {
		return invalid("通し番号 0 は使えません")
	}
	return nil
}

// ---- MOTION ----

// Motion はポインタの移動（絶対座標）。X, Y は映像に対する正規化座標（0..1）。
// 失われても次の Motion で上書きされるため通し番号を持たない。
type Motion struct {
	X, Y float32
}

const motionPayloadLen = 8

func (*Motion) Type() MsgType { return TypeMotion }

func (m *Motion) Validate() error {
	if !unitFloat(m.X) || !unitFloat(m.Y) {
		return invalid("MOTION の座標が 0..1 の範囲外です (%v, %v)", m.X, m.Y)
	}
	return nil
}

func unitFloat(f float32) bool {
	return !math.IsNaN(float64(f)) && f >= 0 && f <= 1
}

func appendXY(dst []byte, x, y float32) []byte {
	dst = binary.BigEndian.AppendUint32(dst, math.Float32bits(x))
	return binary.BigEndian.AppendUint32(dst, math.Float32bits(y))
}

func readXY(b []byte) (float32, float32) {
	return math.Float32frombits(binary.BigEndian.Uint32(b[0:4])), math.Float32frombits(binary.BigEndian.Uint32(b[4:8]))
}

func (m *Motion) appendPayload(dst []byte) ([]byte, error) {
	return appendXY(dst, m.X, m.Y), nil
}

func decodeMotion(b []byte) (*Motion, error) {
	if len(b) != motionPayloadLen {
		return nil, invalid("MOTION の長さが不正です (%d bytes)", len(b))
	}
	m := &Motion{}
	m.X, m.Y = readXY(b)
	return m, m.Validate()
}

// ---- BUTTON ----

// Button はポインタのボタン状態の変化。Buttons は変化後に押下中のボタン全体（ButtonLeft など）。
// 押下・解放はその座標で起きたものとして扱う。
type Button struct {
	Seq
	X, Y    float32
	Buttons uint8
}

const buttonPayloadLen = 8 + 8 + 1

func (*Button) Type() MsgType { return TypeButton }

func (b *Button) Validate() error {
	if err := b.validateSeq(); err != nil {
		return err
	}
	if !unitFloat(b.X) || !unitFloat(b.Y) {
		return invalid("BUTTON の座標が 0..1 の範囲外です (%v, %v)", b.X, b.Y)
	}
	if b.Buttons&^buttonMask != 0 {
		return invalid("BUTTON の未定義ボタンビット (0x%02x)", b.Buttons)
	}
	return nil
}

func (b *Button) appendPayload(dst []byte) ([]byte, error) {
	dst = binary.BigEndian.AppendUint64(dst, b.N)
	dst = appendXY(dst, b.X, b.Y)
	return append(dst, b.Buttons), nil
}

func decodeButton(p []byte) (*Button, error) {
	if len(p) != buttonPayloadLen {
		return nil, invalid("BUTTON の長さが不正です (%d bytes)", len(p))
	}
	b := &Button{Seq: Seq{binary.BigEndian.Uint64(p[0:8])}, Buttons: p[16]}
	b.X, b.Y = readXY(p[8:16])
	return b, b.Validate()
}

// ---- WHEEL ----

// Wheel はホイール量（1 ノッチ = 120、正は右・下方向）。0, 0 は不正。
type Wheel struct {
	Seq
	X, Y   float32
	DX, DY int16
}

const wheelPayloadLen = 8 + 8 + 4

func (*Wheel) Type() MsgType { return TypeWheel }

func (w *Wheel) Validate() error {
	if err := w.validateSeq(); err != nil {
		return err
	}
	if !unitFloat(w.X) || !unitFloat(w.Y) {
		return invalid("WHEEL の座標が 0..1 の範囲外です (%v, %v)", w.X, w.Y)
	}
	if w.DX == 0 && w.DY == 0 {
		return invalid("WHEEL の移動量が 0 です")
	}
	return nil
}

func (w *Wheel) appendPayload(dst []byte) ([]byte, error) {
	dst = binary.BigEndian.AppendUint64(dst, w.N)
	dst = appendXY(dst, w.X, w.Y)
	dst = binary.BigEndian.AppendUint16(dst, uint16(w.DX))
	return binary.BigEndian.AppendUint16(dst, uint16(w.DY)), nil
}

func decodeWheel(p []byte) (*Wheel, error) {
	if len(p) != wheelPayloadLen {
		return nil, invalid("WHEEL の長さが不正です (%d bytes)", len(p))
	}
	w := &Wheel{
		Seq: Seq{binary.BigEndian.Uint64(p[0:8])},
		DX:  int16(binary.BigEndian.Uint16(p[16:18])),
		DY:  int16(binary.BigEndian.Uint16(p[18:20])),
	}
	w.X, w.Y = readXY(p[8:16])
	return w, w.Validate()
}

// ---- KEY ----

// Key は物理キーの押下/解放。Code は W3C KeyboardEvent.code（例: "KeyA", "ArrowLeft"）。
type Key struct {
	Seq
	Code string
	Down bool
	Mods uint8 // ModShift など
}

const flagKeyDown = 1 << 0

func (*Key) Type() MsgType { return TypeKey }

func (k *Key) Validate() error {
	if err := k.validateSeq(); err != nil {
		return err
	}
	if !isKeyCode(k.Code) {
		return invalid("KEY の code が不正です %q", k.Code)
	}
	if k.Mods&^modMask != 0 {
		return invalid("KEY の未定義修飾ビット (0x%02x)", k.Mods)
	}
	return nil
}

// isKeyCode は W3C KeyboardEvent.code の書式（英大文字始まりの英数字）かを返す。
func isKeyCode(s string) bool {
	if len(s) == 0 || len(s) > MaxKeyCodeLen || s[0] < 'A' || s[0] > 'Z' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func (k *Key) appendPayload(dst []byte) ([]byte, error) {
	var f byte
	if k.Down {
		f |= flagKeyDown
	}
	dst = binary.BigEndian.AppendUint64(dst, k.N)
	dst = append(dst, f, k.Mods, byte(len(k.Code)))
	return append(dst, k.Code...), nil
}

func decodeKey(p []byte) (*Key, error) {
	if len(p) < 11 {
		return nil, invalid("KEY の長さが不正です (%d bytes)", len(p))
	}
	seq, b := binary.BigEndian.Uint64(p[:8]), p[8:]
	if len(b) != 3+int(b[2]) {
		return nil, invalid("KEY の長さが不正です (%d bytes)", len(p))
	}
	if b[0]&^flagKeyDown != 0 {
		return nil, invalid("KEY の未定義フラグ (0x%02x)", b[0])
	}
	k := &Key{Seq: Seq{seq}, Down: b[0]&flagKeyDown != 0, Mods: b[1], Code: string(b[3:])}
	return k, k.Validate()
}

// ---- TEXT ----

// Text は IME などで確定済みの文字列（UTF-8）。
type Text struct {
	Seq
	Text string
}

func (*Text) Type() MsgType { return TypeText }

func (t *Text) Validate() error {
	if err := t.validateSeq(); err != nil {
		return err
	}
	if len(t.Text) == 0 || len(t.Text) > MaxTextBytes {
		return invalid("TEXT の長さが不正です (%d bytes)", len(t.Text))
	}
	if !utf8.ValidString(t.Text) {
		return invalid("TEXT が UTF-8 として不正です")
	}
	for _, r := range t.Text {
		// 改行とタブ以外の制御文字は受理しない（制御キーは KEY で送る）
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return invalid("TEXT に制御文字が含まれています (U+%04X)", r)
		}
	}
	return nil
}

func (t *Text) appendPayload(dst []byte) ([]byte, error) {
	dst = binary.BigEndian.AppendUint64(dst, t.N)
	return append(dst, t.Text...), nil
}

func decodeText(b []byte) (*Text, error) {
	if len(b) < 8 {
		return nil, invalid("TEXT の長さが不正です (%d bytes)", len(b))
	}
	t := &Text{Seq: Seq{binary.BigEndian.Uint64(b[:8])}, Text: string(b[8:])}
	return t, t.Validate()
}

// ---- CONTROL ----

// CONTROL の種別
const (
	CtrlKeyframeRequest = "keyframe_request" // gateway → helper
	CtrlSetVideo        = "set_video"        // gateway → helper
	CtrlVideoInfo       = "video_info"       // helper → gateway
	CtrlInputEcho       = "input_echo"       // helper → gateway
	CtrlReleaseAll      = "release_all"      // gateway → helper（v1）
	CtrlCaptureStart    = "capture_start"    // gateway → helper（capture_on_demand、2026-12-14 追加）
	CtrlCaptureStop     = "capture_stop"     // gateway → helper（capture_on_demand、2026-12-14 追加）
	CtrlSetTextMethod   = "set_text_method"  // gateway → helper（text_method_select、2026-12-15 追加）
	CtrlTextMethod      = "text_method"      // helper → gateway（text_method_select、2026-12-15 追加）
	CtrlScrollPref      = "scroll_pref"      // helper → gateway（2026-12-15 追加。ホストのスクロールの向きの設定）
	CtrlSetCursorMode   = "set_cursor_mode"  // gateway → helper（cursor_metadata、2026-12-15 追加）
	CtrlCursorMode      = "cursor_mode"      // helper → gateway（cursor_metadata、2026-12-15 追加）
	// CtrlIMEReverted は、ホストの入力ソース（IBus のグローバルエンジン）が外から変えられていたため、ヘルパーが
	// y2-remote-commit に戻したことの通知（helper → gateway。フィールドなし。2026-12-19 追加）
	CtrlIMEReverted = "ime_reverted"
)

// Control は JSON で表現する制御メッセージ。Kind ごとに使うフィールドが異なる。
type Control struct {
	Kind   string `json:"type"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	FPS    int    `json:"fps,omitempty"`
	Text   string `json:"text,omitempty"`
	// Encoder は video_info だけで使う任意のフィールド。ヘルパーが使っているエンコーダの名前（例 x264enc、vah264lpenc）
	Encoder string `json:"encoder,omitempty"`
	// Method は set_text_method（求める方法）と text_method（現在の方法）で使う。TextMethodIBus / TextMethodClipboard
	Method string `json:"method,omitempty"`
	// Methods は text_method で使う。ヘルパーが使える方法の一覧（重複なし、Method を含む）
	Methods []string `json:"methods,omitempty"`
	// Natural は scroll_pref だけで使う（必須）。ホストのタッチパッドの「自然なスクロール」の設定。
	// クライアントは、2 本指のスクロールの向きをこれに合わせる
	Natural *bool `json:"natural,omitempty"`
	// Mode は set_cursor_mode（求める方式）と cursor_mode（現在の方式）で使う。CursorModeClient / CursorModeEmbedded
	Mode string `json:"mode,omitempty"`
	// Modes は cursor_mode で使う。ヘルパーが使える方式の一覧（重複なし、Mode を含む）
	Modes []string `json:"modes,omitempty"`
}

func (*Control) Type() MsgType { return TypeControl }

func (c *Control) Validate() error {
	if (c.Kind == CtrlScrollPref) != (c.Natural != nil) {
		return invalid("natural は scroll_pref だけに、必ず指定します（%s）", c.Kind)
	}
	if c.Kind != CtrlSetTextMethod && c.Kind != CtrlTextMethod && (c.Method != "" || c.Methods != nil) {
		return invalid("%s に method / methods は指定しません", c.Kind)
	}
	if c.Kind != CtrlSetCursorMode && c.Kind != CtrlCursorMode && (c.Mode != "" || c.Modes != nil) {
		return invalid("%s に mode / modes は指定しません", c.Kind)
	}
	switch c.Kind {
	case CtrlSetCursorMode, CtrlCursorMode:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s に余分なフィールドがあります", c.Kind)
		}
		if err := validateChoice(c.Kind, c.Mode, c.Modes, c.Kind == CtrlCursorMode, IsCursorMode); err != nil {
			return err
		}
	case CtrlSetTextMethod, CtrlTextMethod:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s に余分なフィールドがあります", c.Kind)
		}
		if !IsTextMethod(c.Method) {
			return invalid("%s の method が不正です (%q)", c.Kind, c.Method)
		}
		if c.Kind == CtrlSetTextMethod {
			if c.Methods != nil {
				return invalid("set_text_method に methods は指定しません")
			}
			break
		}
		if len(c.Methods) == 0 || len(c.Methods) > 2 {
			return invalid("text_method の methods が不正です")
		}
		seen := map[string]bool{}
		for _, m := range c.Methods {
			if !IsTextMethod(m) || seen[m] {
				return invalid("text_method の methods が不正です (%q)", m)
			}
			seen[m] = true
		}
		if !seen[c.Method] {
			return invalid("text_method の method が methods に含まれていません")
		}
	case CtrlKeyframeRequest, CtrlReleaseAll, CtrlCaptureStart, CtrlCaptureStop, CtrlScrollPref, CtrlIMEReverted:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s に余分なフィールドがあります", c.Kind)
		}
	case CtrlSetVideo, CtrlVideoInfo:
		if c.Text != "" {
			return invalid("%s に text は指定しません", c.Kind)
		}
		if c.Encoder != "" && (c.Kind != CtrlVideoInfo || !isIdent(c.Encoder, 32)) {
			return invalid("%s の encoder が不正です (%q)", c.Kind, c.Encoder)
		}
		if c.Width < 160 || c.Width > 7680 || c.Width%2 != 0 ||
			c.Height < 120 || c.Height > 4320 || c.Height%2 != 0 {
			return invalid("%s の解像度が不正です (%dx%d)", c.Kind, c.Width, c.Height)
		}
		if c.FPS < 1 || c.FPS > 120 {
			return invalid("%s の fps が不正です (%d)", c.Kind, c.FPS)
		}
	case CtrlInputEcho:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Encoder != "" {
			return invalid("input_echo に余分なフィールドがあります")
		}
		if c.Text == "" || len(c.Text) > MaxEchoLen || !utf8.ValidString(c.Text) {
			return invalid("input_echo の text が不正です")
		}
	default:
		return invalid("未知の CONTROL 種別 %q", c.Kind)
	}
	return nil
}

// validateChoice は「求める・現在の値（v）」と「使える値の一覧（list）」の組を検証する。
// withList が false（求める側）なら list は指定しない。true なら 1〜2 個で重複がなく、v を含む。
func validateChoice(kind, v string, list []string, withList bool, known func(string) bool) error {
	if !known(v) {
		return invalid("%s の値が不正です (%q)", kind, v)
	}
	if !withList {
		if list != nil {
			return invalid("%s に一覧は指定しません", kind)
		}
		return nil
	}
	if len(list) == 0 || len(list) > 2 {
		return invalid("%s の一覧が不正です", kind)
	}
	seen := map[string]bool{}
	for _, m := range list {
		if !known(m) || seen[m] {
			return invalid("%s の一覧が不正です (%q)", kind, m)
		}
		seen[m] = true
	}
	if !seen[v] {
		return invalid("%s の値が一覧に含まれていません", kind)
	}
	return nil
}

func (c *Control) appendPayload(dst []byte) ([]byte, error) {
	return appendJSON(dst, c, MaxControlPayload)
}

func decodeControl(b []byte) (*Control, error) {
	if len(b) > MaxControlPayload {
		return nil, invalid("CONTROL が大きすぎます (%d bytes)", len(b))
	}
	c := &Control{}
	if err := strictJSON(b, c); err != nil {
		return nil, err
	}
	return c, c.Validate()
}

// ---- 共通 ----

// DecodePayload は type と payload から Message を復元し、内容を検証する。
func DecodePayload(t MsgType, p []byte) (Message, error) {
	switch t {
	case TypeHello:
		return decodeHello(p)
	case TypeVideoFrame:
		return decodeVideoFrame(p)
	case TypeMotion:
		return decodeMotion(p)
	case TypeButton:
		return decodeButton(p)
	case TypeWheel:
		return decodeWheel(p)
	case TypeKey:
		return decodeKey(p)
	case TypeText:
		return decodeText(p)
	case TypeControl:
		return decodeControl(p)
	case TypeCursorShape:
		return decodeCursorShape(p)
	case TypeCursorState:
		return decodeCursorState(p)
	}
	return nil, ErrUnknownType
}

func appendJSON(dst []byte, v any, limit int) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, invalid("JSON が大きすぎます (%d bytes)", len(b))
	}
	return append(dst, b...), nil
}

// strictJSON は未知フィールドと末尾のゴミを拒否して JSON を読む。
func strictJSON(b []byte, v any) error {
	if !utf8.Valid(b) {
		return invalid("JSON が UTF-8 として不正です")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("JSON を解釈できません: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalid("JSON の後ろに余分なデータがあります")
	}
	return nil
}

func isIdent(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}
