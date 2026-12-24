package keymap

import (
	"regexp"
	"testing"
)

func TestKnownCodes(t *testing.T) {
	cases := map[string]uint32{
		"KeyA": 30, "KeyZ": 44, "KeyQ": 16, "KeyM": 50,
		"Digit1": 2, "Digit0": 11,
		"Enter": 28, "Escape": 1, "Backspace": 14, "Tab": 15, "Space": 57,
		"ArrowUp": 103, "ArrowDown": 108, "ArrowLeft": 105, "ArrowRight": 106,
		"ShiftLeft": 42, "ShiftRight": 54, "ControlLeft": 29, "ControlRight": 97,
		"AltLeft": 56, "AltRight": 100, "MetaLeft": 125, "MetaRight": 126, "CapsLock": 58,
		"F1": 59, "F10": 68, "F11": 87, "F12": 88, "F24": 194,
		"NumpadEnter": 96, "Numpad0": 82, "Delete": 111, "Home": 102, "End": 107,
		"IntlRo": 89, "IntlYen": 124, "Convert": 92, "NonConvert": 94, "KanaMode": 93,
		"Lang1": 122, "Lang2": 123,
	}
	for code, want := range cases {
		got, ok := Evdev(code)
		if !ok || got != want {
			t.Errorf("%s: got %d,%v want %d", code, got, ok, want)
		}
	}
}

func TestUnknownCode(t *testing.T) {
	for _, c := range []string{"", "keya", "Unidentified", "Fn", "KeyAA"} {
		if _, ok := Evdev(c); ok {
			t.Errorf("%q should not be in the table", c)
		}
	}
}

// Every code in the table matches the IPC format, and evdev key codes are unique and within range (1..255).
func TestTableConsistency(t *testing.T) {
	re := regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,31}$`)
	seen := map[uint32]string{}
	for code, k := range table {
		if !re.MatchString(code) {
			t.Errorf("invalid code format: %q", code)
		}
		if k == 0 || k > 255 {
			t.Errorf("%s: key code out of range %d", code, k)
		}
		if prev, dup := seen[k]; dup {
			t.Errorf("key code %d is duplicated in %s and %s", k, prev, code)
		}
		seen[k] = code
	}
	if Len() < 140 {
		t.Errorf("table too small: %d", Len())
	}
}

// Keys that enter characters never have their names logged (passwords in fields sent as key input, etc.; 2026-12-15)
func TestLogName(t *testing.T) {
	for _, c := range []string{"KeyA", "KeyZ", "Digit0", "Digit9", "Minus", "Equal", "BracketLeft", "BracketRight",
		"Backslash", "Backquote", "Semicolon", "Quote", "Comma", "Period", "Slash", "Space", "IntlRo", "IntlYen", "IntlBackslash",
		"Numpad1", "NumpadAdd", "NumpadDecimal", "UnknownKey", ""} {
		if got := LogName(c); got != MaskedKey {
			t.Errorf("LogName(%q) = %q (should be masked)", c, got)
		}
	}
	for _, c := range []string{"ShiftLeft", "ControlRight", "Enter", "Escape", "Backspace", "Tab", "ArrowUp", "F5", "F24", "KanaMode"} {
		if got := LogName(c); got != c {
			t.Errorf("LogName(%q) = %q (should be returned as is)", c, got)
		}
	}
	// Every character key in the table (letters, digits) is masked
	for c := range table {
		if (len(c) == 4 && c[:3] == "Key") || (len(c) == 6 && c[:5] == "Digit") {
			if LogName(c) != MaskedKey {
				t.Errorf("LogName(%q) is not masked", c)
			}
		}
	}
}
