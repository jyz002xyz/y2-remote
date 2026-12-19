// Package scancode converts W3C KeyboardEvent.code to the scan codes that SendInput takes with KEYEVENTF_SCANCODE
// (PC/AT set 1; Extended means the E0 prefix, sent with KEYEVENTF_EXTENDEDKEY). Design: docs/HELPER-WINDOWS.md.
//
// Like the evdev table of helper-linux, code and scan codes are physical key positions, so the conversion does not
// depend on the keyboard layout; the host's layout decides which character a key produces.
// Values follow the W3C UI Events KeyboardEvent code Values and Chromium's dom_code_data.inc (Windows column).
package scancode

// Key is one scan code.
type Key struct {
	Code     uint16
	Extended bool // E0 prefix: KEYEVENTF_EXTENDEDKEY
}

// Lookup returns the scan code for code. Codes missing from the table return ok=false (the helper logs and ignores
// them, as helper-linux does).
func Lookup(code string) (Key, bool) {
	k, ok := table[code]
	return k, ok
}

func n(c uint16) Key { return Key{Code: c} }
func e(c uint16) Key { return Key{Code: c, Extended: true} }

var table = map[string]Key{
	// Writing system keys
	"Backquote": n(0x29), "Digit1": n(0x02), "Digit2": n(0x03), "Digit3": n(0x04), "Digit4": n(0x05),
	"Digit5": n(0x06), "Digit6": n(0x07), "Digit7": n(0x08), "Digit8": n(0x09), "Digit9": n(0x0A),
	"Digit0": n(0x0B), "Minus": n(0x0C), "Equal": n(0x0D), "IntlYen": n(0x7D),
	"KeyQ": n(0x10), "KeyW": n(0x11), "KeyE": n(0x12), "KeyR": n(0x13), "KeyT": n(0x14), "KeyY": n(0x15),
	"KeyU": n(0x16), "KeyI": n(0x17), "KeyO": n(0x18), "KeyP": n(0x19), "BracketLeft": n(0x1A),
	"BracketRight": n(0x1B), "Backslash": n(0x2B),
	"KeyA": n(0x1E), "KeyS": n(0x1F), "KeyD": n(0x20), "KeyF": n(0x21), "KeyG": n(0x22), "KeyH": n(0x23),
	"KeyJ": n(0x24), "KeyK": n(0x25), "KeyL": n(0x26), "Semicolon": n(0x27), "Quote": n(0x28),
	"IntlBackslash": n(0x56), "KeyZ": n(0x2C), "KeyX": n(0x2D), "KeyC": n(0x2E), "KeyV": n(0x2F),
	"KeyB": n(0x30), "KeyN": n(0x31), "KeyM": n(0x32), "Comma": n(0x33), "Period": n(0x34), "Slash": n(0x35),
	"IntlRo": n(0x73),

	// Functional keys
	"AltLeft": n(0x38), "AltRight": e(0x38), "CapsLock": n(0x3A), "ContextMenu": e(0x5D),
	"ControlLeft": n(0x1D), "ControlRight": e(0x1D), "Enter": n(0x1C), "MetaLeft": e(0x5B), "MetaRight": e(0x5C),
	"ShiftLeft": n(0x2A), "ShiftRight": n(0x36), "Space": n(0x39), "Tab": n(0x0F), "Backspace": n(0x0E),
	"Convert": n(0x79), "KanaMode": n(0x70), "NonConvert": n(0x7B), "Lang1": n(0x72), "Lang2": n(0x71),

	// Control pad and arrows
	"Delete": e(0x53), "End": e(0x4F), "Home": e(0x47), "Insert": e(0x52), "PageDown": e(0x51), "PageUp": e(0x49),
	"ArrowDown": e(0x50), "ArrowLeft": e(0x4B), "ArrowRight": e(0x4D), "ArrowUp": e(0x48),

	// Numpad (NumLock is E0 45; Pause is the non-extended 45, as Windows reports them)
	"NumLock": e(0x45), "Numpad0": n(0x52), "Numpad1": n(0x4F), "Numpad2": n(0x50), "Numpad3": n(0x51),
	"Numpad4": n(0x4B), "Numpad5": n(0x4C), "Numpad6": n(0x4D), "Numpad7": n(0x47), "Numpad8": n(0x48),
	"Numpad9": n(0x49), "NumpadAdd": n(0x4E), "NumpadComma": n(0x7E), "NumpadDecimal": n(0x53),
	"NumpadDivide": e(0x35), "NumpadEnter": e(0x1C), "NumpadEqual": n(0x59), "NumpadMultiply": n(0x37),
	"NumpadSubtract": n(0x4A),

	// Function section
	"Escape": n(0x01), "F1": n(0x3B), "F2": n(0x3C), "F3": n(0x3D), "F4": n(0x3E), "F5": n(0x3F), "F6": n(0x40),
	"F7": n(0x41), "F8": n(0x42), "F9": n(0x43), "F10": n(0x44), "F11": n(0x57), "F12": n(0x58),
	"F13": n(0x64), "F14": n(0x65), "F15": n(0x66), "F16": n(0x67), "F17": n(0x68), "F18": n(0x69),
	"F19": n(0x6A), "F20": n(0x6B), "F21": n(0x6C), "F22": n(0x6D), "F23": n(0x6E), "F24": n(0x76),
	"PrintScreen": e(0x37), "ScrollLock": n(0x46), "Pause": n(0x45),

	// Media and browser keys
	"AudioVolumeMute": e(0x20), "AudioVolumeDown": e(0x2E), "AudioVolumeUp": e(0x30),
	"MediaTrackNext": e(0x19), "MediaPlayPause": e(0x22), "MediaTrackPrevious": e(0x10), "MediaStop": e(0x24),
	"BrowserBack": e(0x6A), "BrowserForward": e(0x69), "BrowserRefresh": e(0x67), "BrowserHome": e(0x32),
	"BrowserSearch": e(0x65), "BrowserFavorites": e(0x66), "BrowserStop": e(0x68), "LaunchMail": e(0x6C),
	"Power": e(0x5E), "Sleep": e(0x5F), "WakeUp": e(0x63),
}
