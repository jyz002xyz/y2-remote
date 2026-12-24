// Package keymap converts W3C KeyboardEvent.code to Linux evdev key codes (KEY_* in linux/input-event-codes.h).
//
// Both code and evdev key codes represent the physical position of a key, so this conversion does not depend on the
// keyboard layout (us, jp, etc.). Which character is produced is decided by the host's keyboard layout.
// The mapping follows the W3C UI Events KeyboardEvent code Values and Chromium's dom_code_data.inc (evdev = XKB key
// code - 8).
package keymap

import "fmt"

// Evdev returns the evdev key code for code. Codes missing from the table return ok=false.
func Evdev(code string) (uint32, bool) {
	k, ok := table[code]
	return k, ok
}

// LogName returns the key name to write to logs. Keys that enter characters (letters, digits, symbols, space, numpad
// digits, etc.) are masked as MaskedKey; modifier, control, navigation and function keys are returned as they are.
// This keeps the content of fields sent as key input (for passwords; decided 2026-12-15) out of -debug logs and
// release_all records.
func LogName(code string) string {
	if nonCharacter[code] {
		return code
	}
	return MaskedKey
}

// MaskedKey is the name LogName returns for character keys.
const MaskedKey = "(char-key)"

// nonCharacter lists the keys whose names may appear in logs (keys that do not enter characters). Codes missing from
// the table are masked too
var nonCharacter = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range []string{
		"Enter", "Escape", "Backspace", "Tab", "CapsLock", "NumLock", "ScrollLock", "PrintScreen", "Pause",
		"Insert", "Home", "PageUp", "Delete", "End", "PageDown", "ArrowRight", "ArrowLeft", "ArrowDown", "ArrowUp",
		"ContextMenu", "Power", "NumpadEnter",
		"ControlLeft", "ShiftLeft", "AltLeft", "MetaLeft", "ControlRight", "ShiftRight", "AltRight", "MetaRight",
		"KanaMode", "Convert", "NonConvert", "Lang1", "Lang2",
		// not Backquote: it switches the input method on a JIS keyboard but enters a character on others
	} {
		m[c] = true
	}
	for i := 1; i <= 24; i++ {
		m[fmt.Sprintf("F%d", i)] = true
	}
	return m
}()

// Len is the number of table entries (for tests).
func Len() int { return len(table) }

var table = map[string]uint32{
	// Letters (positions; KeyA is the position of A on the US layout)
	"KeyA": 30, "KeyB": 48, "KeyC": 46, "KeyD": 32, "KeyE": 18, "KeyF": 33, "KeyG": 34, "KeyH": 35,
	"KeyI": 23, "KeyJ": 36, "KeyK": 37, "KeyL": 38, "KeyM": 50, "KeyN": 49, "KeyO": 24, "KeyP": 25,
	"KeyQ": 16, "KeyR": 19, "KeyS": 31, "KeyT": 20, "KeyU": 22, "KeyV": 47, "KeyW": 17, "KeyX": 45,
	"KeyY": 21, "KeyZ": 44,

	// Digit row
	"Digit1": 2, "Digit2": 3, "Digit3": 4, "Digit4": 5, "Digit5": 6,
	"Digit6": 7, "Digit7": 8, "Digit8": 9, "Digit9": 10, "Digit0": 11,

	// Symbols and editing
	"Enter": 28, "Escape": 1, "Backspace": 14, "Tab": 15, "Space": 57,
	"Minus": 12, "Equal": 13, "BracketLeft": 26, "BracketRight": 27, "Backslash": 43,
	"Semicolon": 39, "Quote": 40, "Backquote": 41, "Comma": 51, "Period": 52, "Slash": 53,
	"CapsLock": 58, "IntlBackslash": 86,

	// Function keys
	"F1": 59, "F2": 60, "F3": 61, "F4": 62, "F5": 63, "F6": 64, "F7": 65, "F8": 66, "F9": 67, "F10": 68,
	"F11": 87, "F12": 88, "F13": 183, "F14": 184, "F15": 185, "F16": 186, "F17": 187, "F18": 188,
	"F19": 189, "F20": 190, "F21": 191, "F22": 192, "F23": 193, "F24": 194,

	// Control and navigation
	"PrintScreen": 99, "ScrollLock": 70, "Pause": 119,
	"Insert": 110, "Home": 102, "PageUp": 104, "Delete": 111, "End": 107, "PageDown": 109,
	"ArrowRight": 106, "ArrowLeft": 105, "ArrowDown": 108, "ArrowUp": 103,
	"ContextMenu": 127, "Power": 116,

	// Numpad
	"NumLock": 69, "NumpadDivide": 98, "NumpadMultiply": 55, "NumpadSubtract": 74, "NumpadAdd": 78,
	"NumpadEnter": 96, "NumpadDecimal": 83, "NumpadEqual": 117, "NumpadComma": 121,
	"Numpad1": 79, "Numpad2": 80, "Numpad3": 81, "Numpad4": 75, "Numpad5": 76,
	"Numpad6": 77, "Numpad7": 71, "Numpad8": 72, "Numpad9": 73, "Numpad0": 82,
	"NumpadParenLeft": 179, "NumpadParenRight": 180,

	// Modifiers
	"ControlLeft": 29, "ShiftLeft": 42, "AltLeft": 56, "MetaLeft": 125,
	"ControlRight": 97, "ShiftRight": 54, "AltRight": 100, "MetaRight": 126,

	// Japanese and other international keys
	"IntlRo":     89,  // KEY_RO (JIS "ro" / backslash key)
	"IntlYen":    124, // KEY_YEN (JIS yen key)
	"KanaMode":   93,  // KEY_KATAKANAHIRAGANA
	"Convert":    92,  // KEY_HENKAN (Henkan / convert)
	"NonConvert": 94,  // KEY_MUHENKAN (Muhenkan / non-convert)
	"Lang1":      122, // KEY_HANGEUL (the Mac "Kana" key also arrives with this code)
	"Lang2":      123, // KEY_HANJA (the Mac "Eisu" key also arrives with this code)
	"Lang3":      90,  // KEY_KATAKANA
	"Lang4":      91,  // KEY_HIRAGANA
	"Lang5":      85,  // KEY_ZENKAKUHANKAKU (Hankaku/Zenkaku)

	// Media and browser
	"AudioVolumeMute": 113, "AudioVolumeDown": 114, "AudioVolumeUp": 115,
	"MediaTrackNext": 163, "MediaPlayPause": 164, "MediaTrackPrevious": 165, "MediaStop": 166,
	"BrowserBack": 158, "BrowserForward": 159, "BrowserRefresh": 173, "BrowserHome": 172,
	"BrowserSearch": 217, "BrowserFavorites": 156, "BrowserStop": 128,
	"Help": 138, "Again": 129, "Undo": 131, "Copy": 133, "Paste": 135, "Cut": 137, "Find": 136, "Open": 134, "Props": 130,
	"Sleep": 142, "WakeUp": 143, "Eject": 161, "LaunchMail": 155,
}
