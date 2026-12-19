// Package keylayout finds the host's keyboard layout for HELLO host_layout and secure input (docs/HELPER-WINDOWS.md
// section 4): the layout of the foreground thread (GetKeyboardLayout) and the keyboard type (GetKeyboardType).
package keylayout

import (
	"fmt"

	"github.com/jyz002xyz/y2-remote/ipc"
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
