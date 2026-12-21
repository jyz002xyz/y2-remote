// Package keylayout finds the host's keyboard layout for HELLO host_layout and secure input (docs/HELPER-WINDOWS.md
// section 4): the layout of the foreground thread (GetKeyboardLayout) and the keyboard type (GetKeyboardType).
package keylayout

import (
	"fmt"

	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

const (
	langJapanese  = 0x0411
	langEnglishUS = 0x0409
	// kbTypeJapanese is GetKeyboardType(0) for Japanese keyboards
	kbTypeJapanese = 7
)

// FromHKL decides the layout from an input locale handle (HKL) and the keyboard type. The low word of the HKL is the
// language; the high word identifies the physical layout (equal to the language for the default layout of that
// language, a different value for variants such as Dvorak).
// Japanese with a Japanese keyboard is "jp"; the default US layout is "us"; anything else is reported as
// "klid-XXXXXXXX" (not a layout secure input can type on: the gateway's host-layout setting decides then).
func FromHKL(hkl uint32, kbType int) string {
	lang := hkl & 0xffff
	device := hkl >> 16
	switch {
	case lang == langJapanese && kbType == kbTypeJapanese:
		return ipc.LayoutJP
	case lang == langEnglishUS && (device == langEnglishUS || device == 0):
		return ipc.LayoutUS
	}
	return fmt.Sprintf("klid-%08x", hkl)
}

// Typed reports the text that a keystroke (a physical key, with or without Shift) types on the layout being checked.
// ok is false when the key types nothing there (or is a dead key).
type Typed func(k keychars.Key) (text string, ok bool)

// MatchKeys checks a layout that FromHKL could not name by what its keys type: if every letter, digit and listed
// symbol of a layout in the shared table (ipc/keychars) is typed by the keystroke the table gives for it, that layout
// ("jp" or "us") is returned, otherwise "". Secure input types characters with exactly these keystrokes, so a layout
// that passes types like the one named (2026-12-21: the test VM's Japanese layout 00000411 on the 101-key layer types
// like US).
func MatchKeys(typed Typed) string {
	for _, layout := range keychars.Layouts() {
		if keysMatch(layout, typed) {
			return layout
		}
	}
	return ""
}

func keysMatch(layout string, typed Typed) bool {
	var rs []rune
	for r := 'a'; r <= 'z'; r++ {
		rs = append(rs, r, r-'a'+'A')
	}
	for r := '0'; r <= '9'; r++ {
		rs = append(rs, r)
	}
	rs = append(rs, keychars.Chars(layout)...)
	for _, r := range rs {
		k, ok := keychars.Lookup(layout, r)
		if !ok {
			return false
		}
		if got, ok := typed(k); !ok || got != string(r) {
			return false
		}
	}
	return true
}
