// Package ipc implements IPC protocol v1 between the y2-remote gateway and the helper.
// See docs/IPC.md for the specification. It is shared by the gateway, the mock helper and the future helper-linux.
package ipc

import (
	"errors"
	"fmt"
)

// ProtocolVersion is the IPC protocol version this package speaks.
// v1 added sequence numbers to input messages and split POINTER into MOTION / BUTTON / WHEEL (docs/IPC.md, chapter 6).
const ProtocolVersion = 1

// MaxFrameLength is the upper limit of the length field (type byte + payload). Exceeding it closes the connection immediately.
const MaxFrameLength = 8 << 20 // 8 MiB

// HeaderSize is the length field (4 bytes) plus the type (1 byte).
const HeaderSize = 5

// MsgType is the message type (1 byte).
type MsgType uint8

const (
	TypeHello      MsgType = 0x01
	TypeVideoFrame MsgType = 0x02
	TypeMotion     MsgType = 0x03 // replaces v0's POINTER (coordinates only, no sequence number)
	TypeKey        MsgType = 0x04
	TypeText       MsgType = 0x05
	TypeControl    MsgType = 0x06
	TypeButton     MsgType = 0x07
	TypeWheel      MsgType = 0x08
	// Cursor shape and state (helper -> gateway, cursor_metadata capability, added 2026-12-15)
	TypeCursorShape MsgType = 0x09
	TypeCursorState MsgType = 0x0a
	// Clipboard sharing (both directions, clipboard capability, added 2026-12-19; docs/CLIPBOARD.md)
	TypeClipControl MsgType = 0x0b
	TypeClipData    MsgType = 0x0c
	// Host sound (helper -> gateway, sound capability, added 2026-12-27)
	TypeAudioFrame MsgType = 0x0d

	typeMin = TypeHello
	typeMax = TypeAudioFrame
)

func (t MsgType) String() string {
	switch t {
	case TypeHello:
		return "HELLO"
	case TypeVideoFrame:
		return "VIDEO_FRAME"
	case TypeMotion:
		return "MOTION"
	case TypeKey:
		return "KEY"
	case TypeText:
		return "TEXT"
	case TypeControl:
		return "CONTROL"
	case TypeButton:
		return "BUTTON"
	case TypeWheel:
		return "WHEEL"
	case TypeCursorShape:
		return "CURSOR_SHAPE"
	case TypeCursorState:
		return "CURSOR_STATE"
	case TypeClipControl:
		return "CLIP_CONTROL"
	case TypeClipData:
		return "CLIP_DATA"
	case TypeAudioFrame:
		return "AUDIO_FRAME"
	}
	return fmt.Sprintf("UNKNOWN(0x%02x)", uint8(t))
}

// Roles
const (
	RoleGateway = "gateway"
	RoleHelper  = "helper"
)

// Platforms
const (
	PlatformMacOS        = "macos"
	PlatformWindows      = "windows"
	PlatformLinuxWayland = "linux-wayland"
	PlatformLinuxX11     = "linux-x11"
	PlatformMock         = "mock"
)

// Known capabilities. Unknown capabilities are accepted and ignored for forward compatibility (only their format is validated).
const (
	CapWindowCapture = "window_capture"
	CapTextInput     = "text_input"
	CapClipboard     = "clipboard"
	CapInputEcho     = "input_echo"
	// CapCaptureOnDemand means the helper starts capturing the screen and injecting input only after receiving
	// capture_start, and stops on capture_stop.
	// For helpers that declare it, the gateway sends capture_start / capture_stop according to whether clients
	// are connected (added 2026-12-14).
	// Helpers that do not declare it (such as the mock) keep sending video for the whole connection, as before
	CapCaptureOnDemand = "capture_on_demand"
	// CapTextMethodSelect means the client can switch how the helper inserts committed text (TextMethod*).
	// Helpers that declare it report the current method and the available methods with CONTROL text_method when
	// screen sharing starts and whenever it changes, and accept set_text_method (added 2026-12-15)
	CapTextMethodSelect = "text_method_select"
	// CapCursorMetadata means the helper can report the host cursor with CURSOR_SHAPE / CURSOR_STATE instead of
	// drawing it into the video.
	// Helpers that declare it report the current mode and the available modes with CONTROL cursor_mode when
	// screen sharing starts and whenever it changes, and accept set_cursor_mode (added 2026-12-15)
	CapCursorMetadata = "cursor_metadata"
	// CapSecureInput means the helper detects secure input scenes (the lock screen, password fields), reports them
	// with CONTROL input_scene, types committed text as keystrokes there and accepts host_layout (added 2026-12-19,
	// docs/SECURE-INPUT.md)
	CapSecureInput = "secure_input"
	// CapInputCounts means the helper counts keys and committed text itself and reports them on
	// input_counts_request; the gateway then does not count them (added 2026-12-19, docs/SECURE-INPUT.md)
	CapInputCounts = "input_counts"
	// CapSecureDesktop means the helper handles a secure desktop (Windows: the Winlogon desktop with the lock screen
	// and UAC prompts) and reports with CONTROL desktop whether that desktop is the input desktop (added 2026-12-19,
	// docs/HELPER-WINDOWS.md)
	CapSecureDesktop = "secure_desktop"
	// CapCaptureRecreate means that when the screen sharing session is closed from outside, the helper sends CONTROL
	// capture_closed and keeps running; the gateway answers with capture_stop and sends capture_start again only when a
	// client asks for it with "Reconnect" (added 2026-12-19)
	CapCaptureRecreate = "capture_recreate"
	// CapClipboardFiles means a helper with CapClipboard also exchanges files. Without it the gateway leaves the file
	// kind out of the clipboard policy (the client offers no file transfers), and text and images are shared only
	// (added 2026-12-20; the Windows helper shares text and images first)
	CapClipboardFiles = "clipboard_files"
	// CapSound means the helper can send the sound that the host plays, as AUDIO_FRAME. It records nothing until CONTROL
	// set_sound asks for it, answers with sound_state, and stops when screen sharing ends or the connection closes
	// (added 2026-12-27)
	CapSound = "sound"
	// CapFitScreen means the helper shares a virtual monitor whose size the client can choose (CONTROL set_screen). A
	// helper that shares a real monitor does not declare it (added 2026-12-28)
	CapFitScreen = "fit_screen"
	// CapNoPicture is declared by the gateway: it understands CONTROL no_picture. The helper sends that message only to a
	// gateway that declares it, as an older one closes the connection on an unknown CONTROL (added 2026-12-28)
	CapNoPicture = "no_picture"
	// CapLocksOut means the helper locks the desktop when the last device has left, and that it cannot be unlocked from
	// a device then (-lock-after-use any, on the desktop in front of the machine). The page warns; nothing else follows
	// (added 2026-12-28)
	CapLocksOut = "locks_out"
	// CapTextField means the helper can say whether a text field of the host has the focus. It says nothing until CONTROL
	// watch_field asks for it, and then sends text_field at every change (added 2026-12-28)
	CapTextField = "text_field"
)

// Secure input scenes (CONTROL input_scene)
const (
	SceneNormal   = "normal"
	SceneLocked   = "locked"
	ScenePassword = "password"
	SceneUnknown  = "unknown" // the lock state cannot be determined
)

// IsScene reports whether s is a known input scene.
func IsScene(s string) bool {
	return s == SceneNormal || s == SceneLocked || s == ScenePassword || s == SceneUnknown
}

// Host keyboard layouts (CONTROL host_layout)
const (
	LayoutUS = "us"
	LayoutJP = "jp"
)

// InputCounts are counts of input injected by the helper (CONTROL input_counts). No content, no times, no key
// identities; input in secure scenes is counted only as SecureInputSends.
type InputCounts struct {
	Keys               uint64 `json:"keys"`
	TextIBus           uint64 `json:"text_ibus"`
	TextIBusChars      uint64 `json:"text_ibus_chars"`
	TextClipboard      uint64 `json:"text_clipboard"`
	TextClipboardChars uint64 `json:"text_clipboard_chars"`
	SecureInputSends   uint64 `json:"secure_input_sends"`
	// TextKeyEvent and TextKeyEventChars count committed text sent with the keyevent method (macOS, Windows; added
	// 2026-12-19). Omitted when zero, so helpers without that method send the same JSON as before.
	TextKeyEvent      uint64 `json:"text_keyevent,omitempty"`
	TextKeyEventChars uint64 `json:"text_keyevent_chars,omitempty"`
}

// Cursor drawing modes (the mode of CONTROL cursor_mode / set_cursor_mode)
const (
	CursorModeClient   = "client"   // not drawn into the video; reported with CURSOR_SHAPE / CURSOR_STATE (the client draws it)
	CursorModeEmbedded = "embedded" // drawn into the video
)

// IsCursorMode reports whether m is a known cursor drawing mode.
func IsCursorMode(m string) bool { return m == CursorModeClient || m == CursorModeEmbedded }

// Methods for inserting committed text (the method of CONTROL text_method / set_text_method)
const (
	TextMethodIBus      = "ibus"      // pass committed text through the input method (an IBus engine); does not use the clipboard
	TextMethodClipboard = "clipboard" // put the text on the clipboard and inject the paste key; overwrites the clipboard
	// TextMethodKeyEvent sends the text as Unicode key events (macOS CGEventKeyboardSetUnicodeString, Windows
	// SendInput KEYEVENTF_UNICODE); does not use the clipboard (added 2026-12-19)
	TextMethodKeyEvent = "keyevent"
)

// IsTextMethod reports whether m is a known method for inserting committed text.
func IsTextMethod(m string) bool {
	return m == TextMethodIBus || m == TextMethodClipboard || m == TextMethodKeyEvent
}

// Limits
const (
	MaxHelloPayload   = 4 << 10  // HELLO JSON
	MaxControlPayload = 16 << 10 // CONTROL JSON
	MaxTextBytes      = 1024     // UTF-8 bytes of TEXT (4096 in v0)
	MaxKeyCodeLen     = 32       // length of KeyboardEvent.code
	MaxCapabilities   = 32
	MaxCapabilityLen  = 32
	MaxEchoLen        = 256
)

// Pointer button bits (same assignment as W3C PointerEvent.buttons)
const (
	ButtonLeft    uint8 = 1 << 0
	ButtonRight   uint8 = 1 << 1
	ButtonMiddle  uint8 = 1 << 2
	ButtonBack    uint8 = 1 << 3
	ButtonForward uint8 = 1 << 4
	buttonMask          = ButtonLeft | ButtonRight | ButtonMiddle | ButtonBack | ButtonForward
)

// Modifier key bits
const (
	ModShift    uint8 = 1 << 0
	ModCtrl     uint8 = 1 << 1
	ModAlt      uint8 = 1 << 2
	ModMeta     uint8 = 1 << 3
	ModCapsLock uint8 = 1 << 4
	modMask           = ModShift | ModCtrl | ModAlt | ModMeta | ModCapsLock
)

// Errors. For all of them, the receiving side closes the connection.
var (
	ErrFrameTooLarge  = errors.New("ipc: frame length exceeds the limit")
	ErrEmptyFrame     = errors.New("ipc: frame length is 0")
	ErrUnknownType    = errors.New("ipc: unknown message type")
	ErrInvalidPayload = errors.New("ipc: invalid payload")
	ErrWrongDirection = errors.New("ipc: message type not accepted in this direction")
	ErrHandshake      = errors.New("ipc: HELLO handshake failed")
	ErrPeerUID        = errors.New("ipc: peer UID does not match")
	ErrSequence       = errors.New("ipc: input message sequence numbers are not contiguous")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPayload, fmt.Sprintf(format, a...))
}
