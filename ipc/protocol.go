// Package ipc は y2-remote のゲートウェイとヘルパーの間の IPC プロトコル v1 を実装する。
// 仕様は docs/IPC.md を参照。ゲートウェイ・モックヘルパー・将来の helper-linux で共有する。
package ipc

import (
	"errors"
	"fmt"
)

// ProtocolVersion は本パッケージが話す IPC プロトコルのバージョン。
// v1 で入力系メッセージに通し番号を追加し、POINTER を MOTION / BUTTON / WHEEL に分けた（docs/IPC.md の 6 章）。
const ProtocolVersion = 1

// MaxFrameLength は長さフィールド（type バイト + payload）の上限。これを超えたら即切断する。
const MaxFrameLength = 8 << 20 // 8 MiB

// HeaderSize は長さフィールド（4 バイト）と type（1 バイト）の合計。
const HeaderSize = 5

// MsgType はメッセージ種別（1 バイト）。
type MsgType uint8

const (
	TypeHello      MsgType = 0x01
	TypeVideoFrame MsgType = 0x02
	TypeMotion     MsgType = 0x03 // v0 の POINTER を置き換え（座標のみ、通し番号なし）
	TypeKey        MsgType = 0x04
	TypeText       MsgType = 0x05
	TypeControl    MsgType = 0x06
	TypeButton     MsgType = 0x07
	TypeWheel      MsgType = 0x08
	// カーソルの形と状態（helper → gateway。cursor_metadata capability。2026-12-15 追加）
	TypeCursorShape MsgType = 0x09
	TypeCursorState MsgType = 0x0a

	typeMin = TypeHello
	typeMax = TypeCursorState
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
	}
	return fmt.Sprintf("UNKNOWN(0x%02x)", uint8(t))
}

// 役割
const (
	RoleGateway = "gateway"
	RoleHelper  = "helper"
)

// プラットフォーム
const (
	PlatformMacOS        = "macos"
	PlatformLinuxWayland = "linux-wayland"
	PlatformLinuxX11     = "linux-x11"
	PlatformMock         = "mock"
)

// 既知の capability。未知の capability は前方互換のため受理して無視する（書式のみ検証）。
const (
	CapWindowCapture = "window_capture"
	CapTextInput     = "text_input"
	CapClipboard     = "clipboard"
	CapInputEcho     = "input_echo"
	// CapCaptureOnDemand はヘルパーが「capture_start を受けてから画面の取得と入力の注入を始め、capture_stop で止める」こと。
	// 宣言したヘルパーには、ゲートウェイがクライアントの有無に合わせて capture_start / capture_stop を送る（2026-12-14 追加）。
	// 宣言しないヘルパー（モックなど）は、従来どおり接続中ずっと映像を送る
	CapCaptureOnDemand = "capture_on_demand"
	// CapTextMethodSelect はヘルパーが「確定文字列の入れ方（TextMethod*）をクライアントの操作で切り替えられる」こと。
	// 宣言したヘルパーは、画面共有の開始時と変更時に CONTROL text_method で現在の方法と使える方法を知らせ、
	// set_text_method を受け付ける（2026-12-15 追加）
	CapTextMethodSelect = "text_method_select"
	// CapCursorMetadata はヘルパーが「ホストのカーソルを映像に描き込まず、CURSOR_SHAPE / CURSOR_STATE で知らせられる」こと。
	// 宣言したヘルパーは、画面共有の開始時と変更時に CONTROL cursor_mode で現在の方式と使える方式を知らせ、
	// set_cursor_mode を受け付ける（2026-12-15 追加）
	CapCursorMetadata = "cursor_metadata"
)

// カーソルの描き方（CONTROL の cursor_mode / set_cursor_mode の mode）
const (
	CursorModeClient   = "client"   // 映像に描き込まず、CURSOR_SHAPE / CURSOR_STATE で知らせる（クライアントが描く）
	CursorModeEmbedded = "embedded" // 映像に描き込む
)

// IsCursorMode は m が既知のカーソルの描き方かを返す。
func IsCursorMode(m string) bool { return m == CursorModeClient || m == CursorModeEmbedded }

// 確定文字列の入れ方（CONTROL の text_method / set_text_method の method）
const (
	TextMethodIBus      = "ibus"      // 入力メソッド（IBus のエンジン）で確定文字列を渡す。クリップボードは使わない
	TextMethodClipboard = "clipboard" // クリップボードに入れて貼り付けキーを注入する。クリップボードを上書きする
)

// IsTextMethod は m が既知の確定文字列の入れ方かを返す。
func IsTextMethod(m string) bool { return m == TextMethodIBus || m == TextMethodClipboard }

// 各種上限
const (
	MaxHelloPayload   = 4 << 10  // HELLO の JSON
	MaxControlPayload = 16 << 10 // CONTROL の JSON
	MaxTextBytes      = 1024     // TEXT の UTF-8 バイト数（v0 は 4096）
	MaxKeyCodeLen     = 32       // KeyboardEvent.code の長さ
	MaxCapabilities   = 32
	MaxCapabilityLen  = 32
	MaxEchoLen        = 256
)

// ポインタのボタンビット（W3C PointerEvent.buttons と同じ割り当て）
const (
	ButtonLeft    uint8 = 1 << 0
	ButtonRight   uint8 = 1 << 1
	ButtonMiddle  uint8 = 1 << 2
	ButtonBack    uint8 = 1 << 3
	ButtonForward uint8 = 1 << 4
	buttonMask          = ButtonLeft | ButtonRight | ButtonMiddle | ButtonBack | ButtonForward
)

// 修飾キーのビット
const (
	ModShift    uint8 = 1 << 0
	ModCtrl     uint8 = 1 << 1
	ModAlt      uint8 = 1 << 2
	ModMeta     uint8 = 1 << 3
	ModCapsLock uint8 = 1 << 4
	modMask           = ModShift | ModCtrl | ModAlt | ModMeta | ModCapsLock
)

// エラー。いずれも受け取った側は接続を切断する。
var (
	ErrFrameTooLarge  = errors.New("ipc: フレーム長が上限を超えています")
	ErrEmptyFrame     = errors.New("ipc: フレーム長が 0 です")
	ErrUnknownType    = errors.New("ipc: 未知のメッセージ種別です")
	ErrInvalidPayload = errors.New("ipc: payload が不正です")
	ErrWrongDirection = errors.New("ipc: この向きでは受理しないメッセージ種別です")
	ErrHandshake      = errors.New("ipc: HELLO ハンドシェイクに失敗しました")
	ErrPeerUID        = errors.New("ipc: 接続相手の UID が一致しません")
	ErrSequence       = errors.New("ipc: 入力メッセージの通し番号が連続していません")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPayload, fmt.Sprintf(format, a...))
}
