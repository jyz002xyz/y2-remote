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
			t.Errorf("%q は表にないはず", c)
		}
	}
}

// 表の code はすべて IPC の書式に合い、evdev のキーコードは重複せず、範囲内（1..255）にある。
func TestTableConsistency(t *testing.T) {
	re := regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,31}$`)
	seen := map[uint32]string{}
	for code, k := range table {
		if !re.MatchString(code) {
			t.Errorf("code の書式が不正: %q", code)
		}
		if k == 0 || k > 255 {
			t.Errorf("%s: キーコードが範囲外 %d", code, k)
		}
		if prev, dup := seen[k]; dup {
			t.Errorf("キーコード %d が %s と %s で重複", k, prev, code)
		}
		seen[k] = code
	}
	if Len() < 140 {
		t.Errorf("表が小さすぎる: %d", Len())
	}
}

// 文字を入力するキーは、ログに名前を出さない（キー入力として送る欄のパスワードなど。2026-12-15）
func TestLogName(t *testing.T) {
	for _, c := range []string{"KeyA", "KeyZ", "Digit0", "Digit9", "Minus", "Equal", "BracketLeft", "BracketRight",
		"Backslash", "Semicolon", "Quote", "Comma", "Period", "Slash", "Space", "IntlRo", "IntlYen", "IntlBackslash",
		"Numpad1", "NumpadAdd", "NumpadDecimal", "未知のキー", ""} {
		if got := LogName(c); got != "（文字のキー）" {
			t.Errorf("LogName(%q) = %q（伏せるべき）", c, got)
		}
	}
	for _, c := range []string{"ShiftLeft", "ControlRight", "Enter", "Escape", "Backspace", "Tab", "ArrowUp", "F5", "F24", "KanaMode"} {
		if got := LogName(c); got != c {
			t.Errorf("LogName(%q) = %q（そのまま出すべき）", c, got)
		}
	}
	// 表のすべての文字のキー（英字・数字）が伏せられること
	for c := range table {
		if (len(c) == 4 && c[:3] == "Key") || (len(c) == 6 && c[:5] == "Digit") {
			if LogName(c) != "（文字のキー）" {
				t.Errorf("LogName(%q) が伏せられていない", c)
			}
		}
	}
}
