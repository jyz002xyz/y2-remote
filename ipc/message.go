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

// Message is one message sent or received over IPC.
type Message interface {
	Type() MsgType
	// Validate checks that the content is within the specification. Used both before sending and after receiving.
	Validate() error
	appendPayload(dst []byte) ([]byte, error)
}

// ---- HELLO ----

// Hello is the message (JSON) each side sends exactly once, right after connecting.
type Hello struct {
	Version      int      `json:"version"`
	Role         string   `json:"role"`
	Platform     string   `json:"platform"`
	Capabilities []string `json:"capabilities"`
	// HostLayout is the host's keyboard layout found by the helper ("us", "jp", another xkb name such as "gb" or
	// "us+dvorak", or empty if unknown). HostLayoutFrom says where it was found, for logs. Helper only; optional
	HostLayout     string `json:"host_layout,omitempty"`
	HostLayoutFrom string `json:"host_layout_from,omitempty"`
}

// Limits of the HELLO layout fields
const (
	MaxHostLayout     = 64
	MaxHostLayoutFrom = 200
)

func (*Hello) Type() MsgType { return TypeHello }

func (h *Hello) Validate() error {
	switch h.Role {
	case RoleGateway:
		if h.Platform != "" {
			return invalid("gateway HELLO must not specify platform")
		}
	case RoleHelper:
		switch h.Platform {
		case PlatformMacOS, PlatformLinuxWayland, PlatformLinuxX11, PlatformWindows, PlatformMock:
		default:
			return invalid("unknown platform %q", h.Platform)
		}
	default:
		return invalid("unknown role %q", h.Role)
	}
	if len(h.Capabilities) > MaxCapabilities {
		return invalid("too many capabilities (%d)", len(h.Capabilities))
	}
	for _, c := range h.Capabilities {
		if !isIdent(c, MaxCapabilityLen) {
			return invalid("invalid capability format %q", c)
		}
	}
	if h.Role == RoleGateway && (h.HostLayout != "" || h.HostLayoutFrom != "") {
		return invalid("gateway HELLO must not specify host_layout")
	}
	if !printableASCII(h.HostLayout, MaxHostLayout) || !printableASCII(h.HostLayoutFrom, MaxHostLayoutFrom) {
		return invalid("invalid host_layout or host_layout_from")
	}
	return nil
}

// printableASCII reports whether s is at most max bytes of printable ASCII (no control characters).
func printableASCII(s string, max int) bool {
	if len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// Has reports whether the HELLO has the capability.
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
		return nil, invalid("HELLO is too large (%d bytes)", len(p))
	}
	var raw struct {
		Version        *int     `json:"version"`
		Role           string   `json:"role"`
		Platform       string   `json:"platform"`
		Capabilities   []string `json:"capabilities"`
		HostLayout     string   `json:"host_layout"`
		HostLayoutFrom string   `json:"host_layout_from"`
	}
	if err := strictJSON(p, &raw); err != nil {
		return nil, err
	}
	if raw.Version == nil {
		return nil, invalid("HELLO has no version")
	}
	h := &Hello{Version: *raw.Version, Role: raw.Role, Platform: raw.Platform, Capabilities: raw.Capabilities,
		HostLayout: raw.HostLayout, HostLayoutFrom: raw.HostLayoutFrom}
	return h, h.Validate()
}

// ---- VIDEO_FRAME ----

// VideoFrame is the H.264 Annex-B bytes of one access unit.
type VideoFrame struct {
	PTSMicros uint64
	Keyframe  bool
	Data      []byte // Annex-B (delimited by start codes)
}

const flagKeyframe = 1 << 0

func (*VideoFrame) Type() MsgType { return TypeVideoFrame }

func (v *VideoFrame) Validate() error {
	if !hasStartCode(v.Data) {
		return invalid("VIDEO_FRAME data does not start with an Annex-B start code")
	}
	if 9+len(v.Data)+1 > MaxFrameLength {
		return invalid("VIDEO_FRAME is too large")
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
		return nil, invalid("VIDEO_FRAME is too short (%d bytes)", len(p))
	}
	f := p[8]
	if f&^flagKeyframe != 0 {
		return nil, invalid("VIDEO_FRAME has undefined flags set (0x%02x)", f)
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

// ---- AUDIO_FRAME ----

// AudioFrame is one Opus packet: 20 ms of the host's sound, 48 kHz, two channels.
type AudioFrame struct {
	PTSMicros uint64
	Data      []byte
}

// MaxAudioData is the longest Opus packet accepted (RFC 6716, section 3.4: one frame has at most 1275 bytes).
const MaxAudioData = 1276

func (*AudioFrame) Type() MsgType { return TypeAudioFrame }

func (a *AudioFrame) Validate() error {
	if len(a.Data) == 0 || len(a.Data) > MaxAudioData {
		return invalid("AUDIO_FRAME with %d bytes of sound", len(a.Data))
	}
	return nil
}

func (a *AudioFrame) appendPayload(dst []byte) ([]byte, error) {
	return append(binary.BigEndian.AppendUint64(dst, a.PTSMicros), a.Data...), nil
}

func decodeAudioFrame(p []byte) (*AudioFrame, error) {
	if len(p) < 8 {
		return nil, invalid("AUDIO_FRAME is too short (%d bytes)", len(p))
	}
	a := &AudioFrame{PTSMicros: binary.BigEndian.Uint64(p[:8]), Data: p[8:]}
	return a, a.Validate()
}

// ---- Input sequence numbers ----

// Sequenced is an input message that carries a sequence number (BUTTON / WHEEL / KEY / TEXT).
// Conn.Send numbers them per connection starting at 1, and Conn.Recv detects gaps and regressions.
type Sequenced interface {
	Message
	SeqNo() uint64
	setSeq(uint64)
}

// Seq is the sequence number embedded in input messages.
type Seq struct {
	N uint64
}

func (s *Seq) SeqNo() uint64   { return s.N }
func (s *Seq) setSeq(n uint64) { s.N = n }

func (s *Seq) validateSeq() error {
	if s.N == 0 {
		return invalid("sequence number 0 is not allowed")
	}
	return nil
}

// ---- MOTION ----

// Motion is a pointer movement (absolute coordinates). X, Y are coordinates normalized to the video (0..1).
// It has no sequence number because a lost Motion is overwritten by the next one.
type Motion struct {
	X, Y float32
}

const motionPayloadLen = 8

func (*Motion) Type() MsgType { return TypeMotion }

func (m *Motion) Validate() error {
	if !unitFloat(m.X) || !unitFloat(m.Y) {
		return invalid("MOTION coordinates are outside 0..1 (%v, %v)", m.X, m.Y)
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
		return nil, invalid("invalid MOTION length (%d bytes)", len(b))
	}
	m := &Motion{}
	m.X, m.Y = readXY(b)
	return m, m.Validate()
}

// ---- BUTTON ----

// Button is a change in pointer button state. Buttons is the full set of buttons held after the change (ButtonLeft
// etc.). The press or release is treated as happening at the given coordinates.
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
		return invalid("BUTTON coordinates are outside 0..1 (%v, %v)", b.X, b.Y)
	}
	if b.Buttons&^buttonMask != 0 {
		return invalid("undefined BUTTON bits (0x%02x)", b.Buttons)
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
		return nil, invalid("invalid BUTTON length (%d bytes)", len(p))
	}
	b := &Button{Seq: Seq{binary.BigEndian.Uint64(p[0:8])}, Buttons: p[16]}
	b.X, b.Y = readXY(p[8:16])
	return b, b.Validate()
}

// ---- WHEEL ----

// Wheel is a wheel amount (1 notch = 120; positive is right / down). 0, 0 is invalid.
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
		return invalid("WHEEL coordinates are outside 0..1 (%v, %v)", w.X, w.Y)
	}
	if w.DX == 0 && w.DY == 0 {
		return invalid("WHEEL amount is 0")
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
		return nil, invalid("invalid WHEEL length (%d bytes)", len(p))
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

// Key is a physical key press or release. Code is a W3C KeyboardEvent.code (e.g. "KeyA", "ArrowLeft").
type Key struct {
	Seq
	Code string
	Down bool
	Mods uint8 // ModShift etc.
}

const flagKeyDown = 1 << 0

func (*Key) Type() MsgType { return TypeKey }

func (k *Key) Validate() error {
	if err := k.validateSeq(); err != nil {
		return err
	}
	if !isKeyCode(k.Code) {
		return invalid("invalid KEY code %q", k.Code)
	}
	if k.Mods&^modMask != 0 {
		return invalid("undefined KEY modifier bits (0x%02x)", k.Mods)
	}
	return nil
}

// isKeyCode reports whether s has the format of a W3C KeyboardEvent.code (alphanumeric, starting with an uppercase
// letter).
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
		return nil, invalid("invalid KEY length (%d bytes)", len(p))
	}
	seq, b := binary.BigEndian.Uint64(p[:8]), p[8:]
	if len(b) != 3+int(b[2]) {
		return nil, invalid("invalid KEY length (%d bytes)", len(p))
	}
	if b[0]&^flagKeyDown != 0 {
		return nil, invalid("undefined KEY flags (0x%02x)", b[0])
	}
	k := &Key{Seq: Seq{seq}, Down: b[0]&flagKeyDown != 0, Mods: b[1], Code: string(b[3:])}
	return k, k.Validate()
}

// ---- TEXT ----

// Text is a string (UTF-8) already committed, e.g. by an IME.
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
		return invalid("invalid TEXT length (%d bytes)", len(t.Text))
	}
	if !utf8.ValidString(t.Text) {
		return invalid("TEXT is not valid UTF-8")
	}
	for _, r := range t.Text {
		// Control characters other than newline and tab are rejected (control keys are sent as KEY)
		if (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return invalid("TEXT contains a control character (U+%04X)", r)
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
		return nil, invalid("invalid TEXT length (%d bytes)", len(b))
	}
	t := &Text{Seq: Seq{binary.BigEndian.Uint64(b[:8])}, Text: string(b[8:])}
	return t, t.Validate()
}

// ---- CONTROL ----

// CONTROL kinds
const (
	CtrlKeyframeRequest = "keyframe_request" // gateway -> helper
	CtrlSetVideo        = "set_video"        // gateway -> helper
	CtrlVideoInfo       = "video_info"       // helper -> gateway
	CtrlInputEcho       = "input_echo"       // helper -> gateway
	CtrlReleaseAll      = "release_all"      // gateway -> helper (v1)
	CtrlCaptureStart    = "capture_start"    // gateway -> helper (capture_on_demand, added 2026-12-14)
	CtrlCaptureStop     = "capture_stop"     // gateway -> helper (capture_on_demand, added 2026-12-14)
	CtrlSetTextMethod   = "set_text_method"  // gateway -> helper (text_method_select, added 2026-12-15)
	CtrlTextMethod      = "text_method"      // helper -> gateway (text_method_select, added 2026-12-15)
	CtrlScrollPref      = "scroll_pref"      // helper -> gateway (added 2026-12-15; the host's scroll direction setting)
	CtrlSetCursorMode   = "set_cursor_mode"  // gateway -> helper (cursor_metadata, added 2026-12-15)
	CtrlCursorMode      = "cursor_mode"      // helper -> gateway (cursor_metadata, added 2026-12-15)
	// CtrlIMEReverted notifies that the host's input source (the IBus global engine) had been changed from outside,
	// so the helper switched it back to y2-remote-commit (helper -> gateway, no fields, added 2026-12-19)
	CtrlIMEReverted = "ime_reverted"
	// CtrlTextUndelivered notifies that committed text was dropped because the host has no focused text input (the
	// IBus engine has no focused input context) (helper -> gateway, no fields, added 2026-12-21)
	CtrlTextUndelivered = "text_undelivered"
	// Secure input (docs/SECURE-INPUT.md, added 2026-12-19)
	CtrlInputScene         = "input_scene"          // helper -> gateway (secure_input): scene
	CtrlSecureInputRefused = "secure_input_refused" // helper -> gateway (secure_input): text that cannot be typed was refused; no fields
	CtrlHostLayout         = "host_layout"          // gateway -> helper (secure_input): layout
	CtrlInputCountsRequest = "input_counts_request" // gateway -> helper (input_counts): no fields
	CtrlInputCounts        = "input_counts"         // helper -> gateway (input_counts): counts since the previous request
	// CtrlDesktop reports whether the helper's desktop is the input desktop (helper -> gateway, secure_desktop;
	// Windows; added 2026-12-19): active
	CtrlDesktop = "desktop"
	// CtrlInputBlocked reports whether the host currently drops the helper's injected input (helper -> gateway; no
	// capability; added 2026-12-20): active. Windows: a window of a process with a higher integrity level than the
	// helper (an elevated program) is in the foreground, so UIPI drops all injected mouse and keyboard input. Sent
	// only when the state changes during screen sharing (false is assumed when sharing starts). It never names the
	// window or the program
	CtrlInputBlocked = "input_blocked"
	// CtrlElevatedFront reports whether a window of an elevated program (integrity level above medium) is in the
	// foreground of the user's desktop, as seen by the secure desktop helper (helper -> gateway, secure_desktop;
	// Windows; added 2026-12-21, decision D25): active. While it is, the gateway sends input to the secure helper, which
	// is not subject to UIPI. Sent when the state changes (false is assumed when the connection starts). It never names
	// the window or the program
	CtrlElevatedFront = "elevated_front"
	// CtrlCaptureClosed reports that the screen sharing session was closed from outside (e.g. the stop button in
	// GNOME's top bar) and the capture has ended; the helper keeps running and creates a new session on the next
	// capture_start (helper -> gateway, capture_recreate; added 2026-12-19): reason
	CtrlCaptureClosed = "capture_closed"
	// CtrlKeySource tells the helper where the following KEY messages come from (gateway -> helper, input_counts;
	// added 2026-12-19): source. The gateway sends it only when the source changes, on the same ordered stream as
	// the KEY messages, so the helper can leave keys typed in the key-input field out of its counts.
	CtrlKeySource = "key_source"
	// Host sound (sound capability, added 2026-12-27): active. set_sound (gateway -> helper) starts or stops sending
	// it; sound_state (helper -> gateway) says whether it is being sent: after every set_sound, and when it ends by
	// itself. Off is assumed when screen sharing starts and ends
	CtrlSetSound   = "set_sound"
	CtrlSoundState = "sound_state"
	// CtrlNoPicture tells why there is no picture although screen sharing was asked for (helper -> gateway, only to a
	// gateway with the no_picture capability; added 2026-12-28): reason. Sent only when the helper knows the reason; it
	// holds until the next video frame. Error texts stay in the helper's log
	CtrlNoPicture = "no_picture"
	// CtrlNoLock tells that the desktop will not be locked after use although the host is set to do so, or that it could
	// not be (helper -> gateway, only to a gateway with the no_lock capability; added 2026-12-31): reason. Sent once
	// after screen sharing has started
	CtrlNoLock = "no_lock"
	// CtrlSetScreen asks for a size of the host's virtual monitor (gateway -> helper, fit_screen; added 2026-12-28): width
	// and height, or neither for the usual size. It holds until the next set_screen or the end of the connection. The
	// gateway sends it before capture_start, and again while the screen is shared when the client's size changes
	CtrlSetScreen = "set_screen"
	// Focus of the host's text fields (text_field capability, added 2026-12-28): active. watch_field (gateway -> helper)
	// asks for it or stops it; text_field (helper -> gateway) says whether a text field has the focus: at once if one
	// has, and at every change. Nothing about the field or its application. Not watched is assumed when screen sharing starts
	CtrlWatchField = "watch_field"
	CtrlTextField  = "text_field"
)

// Limits of set_screen
const (
	MinScreenSide   = 320
	MaxScreenSide   = 3840
	MaxScreenPixels = 3840 * 2160
)

// IsScreenSize reports whether set_screen can ask for w x h (0 x 0: the usual size).
func IsScreenSize(w, h int) bool {
	if w == 0 && h == 0 {
		return true
	}
	return w >= MinScreenSide && h >= MinScreenSide && w <= MaxScreenSide && h <= MaxScreenSide && w%2 == 0 && h%2 == 0 &&
		w*h <= MaxScreenPixels
}

// Reasons of CONTROL no_picture
const (
	NoPicturePermission = "permission"  // the system does not allow screen recording (macOS)
	NoPictureDisplayOff = "display_off" // the display is off
	NoPictureFailed     = "failed"      // capturing or encoding failed
)

// IsNoPicture reports whether r is a known reason of no_picture.
func IsNoPicture(r string) bool {
	return r == NoPicturePermission || r == NoPictureDisplayOff || r == NoPictureFailed
}

// Reasons of CONTROL no_lock
const (
	NoLockSeated  = "seated"  // it is the desktop in front of the machine
	NoLockUnclear = "unclear" // it is not certain that a headless session would be locked
	NoLockFailed  = "failed"  // it could not be locked after the last use
)

// IsNoLock reports whether r is a known reason of no_lock.
func IsNoLock(r string) bool { return r == NoLockSeated || r == NoLockUnclear || r == NoLockFailed }

// Sources of CONTROL key_source
const (
	KeySourceDirect   = "direct"   // keys pressed on the client's keyboard (counted outside secure scenes)
	KeySourceKeyField = "keyfield" // keys generated from the key-input field (never counted)
)

// Reasons of CONTROL capture_closed
const (
	CaptureClosedExternal = "external" // closed from outside; the next capture_start creates a new session
	CaptureClosedRepeated = "repeated" // closed from outside repeatedly; capture_start is refused for a while
)

// Control is a control message expressed in JSON. The fields used depend on Kind.
type Control struct {
	Kind   string `json:"type"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	FPS    int    `json:"fps,omitempty"`
	Text   string `json:"text,omitempty"`
	// Encoder is an optional field used only by video_info: the name of the encoder the helper uses (e.g. x264enc,
	// vah264lpenc)
	Encoder string `json:"encoder,omitempty"`
	// Method is used by set_text_method (the requested method) and text_method (the current method).
	// TextMethodIBus / TextMethodClipboard
	Method string `json:"method,omitempty"`
	// Methods is used by text_method: the methods the helper can use (no duplicates, includes Method)
	Methods []string `json:"methods,omitempty"`
	// Natural is used only by scroll_pref (required): the host touchpad's "natural scrolling" setting.
	// The client matches the two-finger scroll direction to it
	Natural *bool `json:"natural,omitempty"`
	// Mode is used by set_cursor_mode (the requested mode) and cursor_mode (the current mode).
	// CursorModeClient / CursorModeEmbedded
	Mode string `json:"mode,omitempty"`
	// Modes is used by cursor_mode: the modes the helper can use (no duplicates, includes Mode)
	Modes []string `json:"modes,omitempty"`
	// Scene is used only by input_scene (required; Scene*)
	Scene string `json:"scene,omitempty"`
	// Layout is used only by host_layout (required; Layout*)
	Layout string `json:"layout,omitempty"`
	// Counts is used only by input_counts (required)
	Counts *InputCounts `json:"counts,omitempty"`
	// Active is used only by desktop, input_blocked, elevated_front, set_sound, sound_state, watch_field and text_field
	// (required)
	Active *bool `json:"active,omitempty"`
	// Reason is used only by capture_closed (CaptureClosed*), no_picture (NoPicture*) and no_lock (NoLock*); required
	Reason string `json:"reason,omitempty"`
	// Source is used only by key_source (required; KeySource*)
	Source string `json:"source,omitempty"`
}

func (*Control) Type() MsgType { return TypeControl }

func (c *Control) Validate() error {
	if (c.Kind == CtrlInputScene) != (c.Scene != "") || (c.Kind == CtrlHostLayout) != (c.Layout != "") ||
		(c.Kind == CtrlInputCounts) != (c.Counts != nil) ||
		(c.Kind == CtrlDesktop || c.Kind == CtrlInputBlocked || c.Kind == CtrlElevatedFront || c.Kind == CtrlSetSound || c.Kind == CtrlSoundState ||
			c.Kind == CtrlWatchField || c.Kind == CtrlTextField) != (c.Active != nil) ||
		(c.Kind == CtrlCaptureClosed || c.Kind == CtrlNoPicture || c.Kind == CtrlNoLock) != (c.Reason != "") || (c.Kind == CtrlKeySource) != (c.Source != "") {
		return invalid("scene / layout / counts / active / reason / source are required for their kind and allowed only there (%s)", c.Kind)
	}
	switch c.Kind {
	case CtrlInputScene, CtrlHostLayout, CtrlInputCounts, CtrlSecureInputRefused, CtrlInputCountsRequest, CtrlDesktop,
		CtrlInputBlocked, CtrlElevatedFront, CtrlCaptureClosed, CtrlKeySource, CtrlTextUndelivered, CtrlSetSound, CtrlSoundState,
		CtrlNoPicture, CtrlNoLock, CtrlWatchField, CtrlTextField:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" || c.Natural != nil ||
			c.Method != "" || c.Methods != nil || c.Mode != "" || c.Modes != nil {
			return invalid("%s has extra fields", c.Kind)
		}
		if c.Kind == CtrlInputScene && !IsScene(c.Scene) {
			return invalid("invalid input_scene scene (%q)", c.Scene)
		}
		if c.Kind == CtrlHostLayout && c.Layout != LayoutUS && c.Layout != LayoutJP {
			return invalid("invalid host_layout layout (%q)", c.Layout)
		}
		if c.Kind == CtrlCaptureClosed && c.Reason != CaptureClosedExternal && c.Reason != CaptureClosedRepeated {
			return invalid("invalid capture_closed reason (%q)", c.Reason)
		}
		if c.Kind == CtrlNoPicture && !IsNoPicture(c.Reason) {
			return invalid("invalid no_picture reason (%q)", c.Reason)
		}
		if c.Kind == CtrlNoLock && !IsNoLock(c.Reason) {
			return invalid("invalid no_lock reason (%q)", c.Reason)
		}
		if c.Kind == CtrlKeySource && c.Source != KeySourceDirect && c.Source != KeySourceKeyField {
			return invalid("invalid key_source source (%q)", c.Source)
		}
		return nil
	}
	if (c.Kind == CtrlScrollPref) != (c.Natural != nil) {
		return invalid("natural is required for scroll_pref and allowed only there (%s)", c.Kind)
	}
	if c.Kind != CtrlSetTextMethod && c.Kind != CtrlTextMethod && (c.Method != "" || c.Methods != nil) {
		return invalid("%s must not specify method / methods", c.Kind)
	}
	if c.Kind != CtrlSetCursorMode && c.Kind != CtrlCursorMode && (c.Mode != "" || c.Modes != nil) {
		return invalid("%s must not specify mode / modes", c.Kind)
	}
	switch c.Kind {
	case CtrlSetCursorMode, CtrlCursorMode:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s has extra fields", c.Kind)
		}
		if err := validateChoice(c.Kind, c.Mode, c.Modes, c.Kind == CtrlCursorMode, IsCursorMode); err != nil {
			return err
		}
	case CtrlSetTextMethod, CtrlTextMethod:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s has extra fields", c.Kind)
		}
		if !IsTextMethod(c.Method) {
			return invalid("invalid %s method (%q)", c.Kind, c.Method)
		}
		if c.Kind == CtrlSetTextMethod {
			if c.Methods != nil {
				return invalid("set_text_method must not specify methods")
			}
			break
		}
		if len(c.Methods) == 0 || len(c.Methods) > 3 {
			return invalid("invalid text_method methods")
		}
		seen := map[string]bool{}
		for _, m := range c.Methods {
			if !IsTextMethod(m) || seen[m] {
				return invalid("invalid text_method methods (%q)", m)
			}
			seen[m] = true
		}
		if !seen[c.Method] {
			return invalid("text_method method is not in methods")
		}
	case CtrlKeyframeRequest, CtrlReleaseAll, CtrlCaptureStart, CtrlCaptureStop, CtrlScrollPref, CtrlIMEReverted:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s has extra fields", c.Kind)
		}
	case CtrlSetScreen:
		if c.FPS != 0 || c.Text != "" || c.Encoder != "" {
			return invalid("%s has extra fields", c.Kind)
		}
		if !IsScreenSize(c.Width, c.Height) {
			return invalid("invalid %s size (%dx%d)", c.Kind, c.Width, c.Height)
		}
	case CtrlSetVideo, CtrlVideoInfo:
		if c.Text != "" {
			return invalid("%s must not specify text", c.Kind)
		}
		if c.Encoder != "" && (c.Kind != CtrlVideoInfo || !isIdent(c.Encoder, 32)) {
			return invalid("invalid %s encoder (%q)", c.Kind, c.Encoder)
		}
		if c.Width < 160 || c.Width > 7680 || c.Width%2 != 0 ||
			c.Height < 120 || c.Height > 4320 || c.Height%2 != 0 {
			return invalid("invalid %s resolution (%dx%d)", c.Kind, c.Width, c.Height)
		}
		if c.FPS < 1 || c.FPS > 120 {
			return invalid("invalid %s fps (%d)", c.Kind, c.FPS)
		}
	case CtrlInputEcho:
		if c.Width != 0 || c.Height != 0 || c.FPS != 0 || c.Encoder != "" {
			return invalid("input_echo has extra fields")
		}
		if c.Text == "" || len(c.Text) > MaxEchoLen || !utf8.ValidString(c.Text) {
			return invalid("invalid input_echo text")
		}
	default:
		return invalid("unknown CONTROL kind %q", c.Kind)
	}
	return nil
}

// validateChoice validates a pair of "requested / current value (v)" and "list of available values (list)".
// If withList is false (the requesting side), list must not be given. If true, list has 1 or 2 entries without
// duplicates and contains v.
func validateChoice(kind, v string, list []string, withList bool, known func(string) bool) error {
	if !known(v) {
		return invalid("invalid %s value (%q)", kind, v)
	}
	if !withList {
		if list != nil {
			return invalid("%s must not specify a list", kind)
		}
		return nil
	}
	if len(list) == 0 || len(list) > 2 {
		return invalid("invalid %s list", kind)
	}
	seen := map[string]bool{}
	for _, m := range list {
		if !known(m) || seen[m] {
			return invalid("invalid %s list (%q)", kind, m)
		}
		seen[m] = true
	}
	if !seen[v] {
		return invalid("%s value is not in the list", kind)
	}
	return nil
}

func (c *Control) appendPayload(dst []byte) ([]byte, error) {
	return appendJSON(dst, c, MaxControlPayload)
}

func decodeControl(b []byte) (*Control, error) {
	if len(b) > MaxControlPayload {
		return nil, invalid("CONTROL is too large (%d bytes)", len(b))
	}
	c := &Control{}
	if err := strictJSON(b, c); err != nil {
		return nil, err
	}
	return c, c.Validate()
}

// ---- Common ----

// DecodePayload reconstructs a Message from a type and a payload and validates its content.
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
	case TypeClipControl:
		return decodeClipControl(p)
	case TypeClipData:
		return ParseClipChunk(p)
	case TypeAudioFrame:
		return decodeAudioFrame(p)
	}
	return nil, ErrUnknownType
}

func appendJSON(dst []byte, v any, limit int) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, invalid("JSON is too large (%d bytes)", len(b))
	}
	return append(dst, b...), nil
}

// strictJSON reads JSON, rejecting unknown fields and trailing garbage.
func strictJSON(b []byte, v any) error {
	if !utf8.Valid(b) {
		return invalid("JSON is not valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return invalid("cannot parse JSON: %v", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalid("extra data after JSON")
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
