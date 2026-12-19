// Package keymap は W3C の KeyboardEvent.code を Linux の evdev のキーコード（linux/input-event-codes.h の KEY_*）に変換する。
//
// code も evdev のキーコードも「キーの物理的な位置」を表すので、この変換はキー配列（us / jp など）に依存しない。
// どの文字になるかは、ホスト側のキー配列（このマシンでは jp）で決まる。
// 対応は W3C の UI Events KeyboardEvent code Values と、Chromium の dom_code_data.inc（evdev = XKB のキーコード - 8）に合わせた。
package keymap

import "fmt"

// Evdev は code に対応する evdev のキーコードを返す。表にない code は ok=false。
func Evdev(code string) (uint32, bool) {
	k, ok := table[code]
	return k, ok
}

// LogName はログに出すときのキーの名前を返す。文字を入力するキー（英字・数字・記号・空白・テンキーの数字など）は
// 「文字のキー」に伏せ、修飾キー・制御キー・移動キー・ファンクションキーなどはそのまま返す。
// キー入力として送る欄（パスワード用。2026-12-15 決定）の内容が、-debug のログや release_all の記録に残らないようにする。
func LogName(code string) string {
	if nonCharacter[code] {
		return code
	}
	return "（文字のキー）"
}

// nonCharacter は、ログに名前を出してよい（文字を入力しない）キー。表にない code も伏せる
var nonCharacter = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range []string{
		"Enter", "Escape", "Backspace", "Tab", "CapsLock", "NumLock", "ScrollLock", "PrintScreen", "Pause",
		"Insert", "Home", "PageUp", "Delete", "End", "PageDown", "ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp",
		"ContextMenu", "Power", "NumpadEnter",
		"ControlLeft", "ShiftLeft", "AltLeft", "MetaLeft", "ControlRight", "ShiftRight", "AltRight", "MetaRight",
		"KanaMode", "Convert", "NonConvert", "Lang1", "Lang2", "Backquote",
	} {
		m[c] = true
	}
	for i := 1; i <= 24; i++ {
		m[fmt.Sprintf("F%d", i)] = true
	}
	return m
}()

// Len は表の項目数（テスト用）。
func Len() int { return len(table) }

var table = map[string]uint32{
	// 英字（位置。KeyA は US 配列の A の位置）
	"KeyA": 30, "KeyB": 48, "KeyC": 46, "KeyD": 32, "KeyE": 18, "KeyF": 33, "KeyG": 34, "KeyH": 35,
	"KeyI": 23, "KeyJ": 36, "KeyK": 37, "KeyL": 38, "KeyM": 50, "KeyN": 49, "KeyO": 24, "KeyP": 25,
	"KeyQ": 16, "KeyR": 19, "KeyS": 31, "KeyT": 20, "KeyU": 22, "KeyV": 47, "KeyW": 17, "KeyX": 45,
	"KeyY": 21, "KeyZ": 44,

	// 数字の段
	"Digit1": 2, "Digit2": 3, "Digit3": 4, "Digit4": 5, "Digit5": 6,
	"Digit6": 7, "Digit7": 8, "Digit8": 9, "Digit9": 10, "Digit0": 11,

	// 記号・編集
	"Enter": 28, "Escape": 1, "Backspace": 14, "Tab": 15, "Space": 57,
	"Minus": 12, "Equal": 13, "BracketLeft": 26, "BracketRight": 27, "Backslash": 43,
	"Semicolon": 39, "Quote": 40, "Backquote": 41, "Comma": 51, "Period": 52, "Slash": 53,
	"CapsLock": 58, "IntlBackslash": 86,

	// ファンクションキー
	"F1": 59, "F2": 60, "F3": 61, "F4": 62, "F5": 63, "F6": 64, "F7": 65, "F8": 66, "F9": 67, "F10": 68,
	"F11": 87, "F12": 88, "F13": 183, "F14": 184, "F15": 185, "F16": 186, "F17": 187, "F18": 188,
	"F19": 189, "F20": 190, "F21": 191, "F22": 192, "F23": 193, "F24": 194,

	// 制御・移動
	"PrintScreen": 99, "ScrollLock": 70, "Pause": 119,
	"Insert": 110, "Home": 102, "PageUp": 104, "Delete": 111, "End": 107, "PageDown": 109,
	"ArrowRight": 106, "ArrowLeft": 105, "ArrowDown": 108, "ArrowUp": 103,
	"ContextMenu": 127, "Power": 116,

	// テンキー
	"NumLock": 69, "NumpadDivide": 98, "NumpadMultiply": 55, "NumpadSubtract": 74, "NumpadAdd": 78,
	"NumpadEnter": 96, "NumpadDecimal": 83, "NumpadEqual": 117, "NumpadComma": 121,
	"Numpad1": 79, "Numpad2": 80, "Numpad3": 81, "Numpad4": 75, "Numpad5": 76,
	"Numpad6": 77, "Numpad7": 71, "Numpad8": 72, "Numpad9": 73, "Numpad0": 82,
	"NumpadParenLeft": 179, "NumpadParenRight": 180,

	// 修飾キー
	"ControlLeft": 29, "ShiftLeft": 42, "AltLeft": 56, "MetaLeft": 125,
	"ControlRight": 97, "ShiftRight": 54, "AltRight": 100, "MetaRight": 126,

	// 日本語・各国語のキー
	"IntlRo":     89,  // KEY_RO（JIS の「ろ」・＼）
	"IntlYen":    124, // KEY_YEN（JIS の ¥）
	"KanaMode":   93,  // KEY_KATAKANAHIRAGANA
	"Convert":    92,  // KEY_HENKAN（変換）
	"NonConvert": 94,  // KEY_MUHENKAN（無変換）
	"Lang1":      122, // KEY_HANGEUL（Mac の「かな」キーもこの code で届く）
	"Lang2":      123, // KEY_HANJA（Mac の「英数」キーもこの code で届く）
	"Lang3":      90,  // KEY_KATAKANA
	"Lang4":      91,  // KEY_HIRAGANA
	"Lang5":      85,  // KEY_ZENKAKUHANKAKU（半角/全角）

	// メディア・ブラウザ
	"AudioVolumeMute": 113, "AudioVolumeDown": 114, "AudioVolumeUp": 115,
	"MediaTrackNext": 163, "MediaPlayPause": 164, "MediaTrackPrevious": 165, "MediaStop": 166,
	"BrowserBack": 158, "BrowserForward": 159, "BrowserRefresh": 173, "BrowserHome": 172,
	"BrowserSearch": 217, "BrowserFavorites": 156, "BrowserStop": 128,
	"Help": 138, "Again": 129, "Undo": 131, "Copy": 133, "Paste": 135, "Cut": 137, "Find": 136, "Open": 134, "Props": 130,
	"Sleep": 142, "WakeUp": 143, "Eject": 161, "LaunchMail": 155,
}
