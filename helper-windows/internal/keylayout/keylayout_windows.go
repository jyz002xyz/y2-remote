//go:build windows

package keylayout

import (
	"golang.org/x/sys/windows"
)

var (
	user32                       = windows.NewLazySystemDLL("user32.dll")
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procGetKeyboardLayout        = user32.NewProc("GetKeyboardLayout")
	procGetKeyboardType          = user32.NewProc("GetKeyboardType")
)

// Detect returns the layout of the foreground window's thread (or of this thread if there is no foreground window)
// and where it was found.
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
	return FromHKL(uint32(hkl), int(int32(kb))), from
}
