//go:build windows

package keylayout

import (
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/scancode"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetKeyboardLayout        = user32.NewProc("GetKeyboardLayout")
	procGetKeyboardType          = user32.NewProc("GetKeyboardType")
	procMapVirtualKeyExW         = user32.NewProc("MapVirtualKeyExW")
	procToUnicodeEx              = user32.NewProc("ToUnicodeEx")
)

const (
	mapvkVscToVkEx = 3    // MAPVK_VSC_TO_VK_EX
	vkShift        = 0x10 // VK_SHIFT
	vkLShift       = 0xa0 // VK_LSHIFT
	// ToUnicodeEx flag (Windows 10 1607 and later): do not change the keyboard state, so that checking a dead key
	// leaves nothing behind for the next key typed in this thread
	toUnicodeNoStateChange = 0x4
)

// Detect returns the layout of the foreground window's thread (or of this thread if there is no foreground window)
// and where it was found. A layout that FromHKL cannot name is checked by what its keys type (MatchKeys): the test VM's
// Japanese layout on the 101-key layer (HKL 04110409, keyboard type 4) types like US.
func Detect() (layout, from string) {
	var tid uintptr
	if hwnd, _, _ := procGetForegroundWindow.Call(); hwnd != 0 {
		tid, _, _ = procGetWindowThreadProcessId.Call(hwnd, 0)
	}
	hkl, _, _ := procGetKeyboardLayout.Call(tid)
	kb, _, _ := procGetKeyboardType.Call(0)
	from = "GetKeyboardLayout (foreground thread)"
	if tid == 0 {
		from = "GetKeyboardLayout (helper thread)"
	}
	layout = FromHKL(uint32(hkl), int(int32(kb)))
	if strings.HasPrefix(layout, "klid-") {
		if m := MatchKeys(typedOn(hkl)); m != "" {
			return m, from + "; " + layout + " types the keys of the " + m + " table"
		}
	}
	return layout, from
}

// typedOn returns what a keystroke types on the layout hkl, without changing any keyboard state.
func typedOn(hkl uintptr) Typed {
	return func(k keychars.Key) (string, bool) {
		sc, ok := scancode.Lookup(k.Code)
		if !ok || sc.Extended {
			return "", false
		}
		vk, _, _ := procMapVirtualKeyExW.Call(uintptr(sc.Code), mapvkVscToVkEx, hkl)
		if vk == 0 {
			return "", false
		}
		var state [256]byte
		if k.Shift {
			state[vkShift] = 0x80
			state[vkLShift] = 0x80
		}
		var buf [8]uint16
		n, _, _ := procToUnicodeEx.Call(vk, uintptr(sc.Code), uintptr(unsafe.Pointer(&state[0])),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), toUnicodeNoStateChange, hkl)
		if c := int32(n); c > 0 && int(c) <= len(buf) {
			return string(utf16.Decode(buf[:c])), true
		}
		return "", false // 0: nothing, negative: a dead key
	}
}
