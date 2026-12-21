//go:build windows

// Package foreground tells whether the foreground window belongs to a process with a higher integrity level than this
// one. While it does, UIPI silently drops everything this process injects with SendInput, wherever it is aimed
// (docs/HELPER-WINDOWS.md D9; SendInput still reports success). The user helper reports it to the client as CONTROL
// input_blocked. Nothing about the window or the program is returned.
package foreground

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	selfOnce  sync.Once
	selfLevel uint32
	selfOK    bool
)

// Elevated reports whether the foreground window's process has a higher integrity level than this process. known is
// false when it cannot be told: no foreground window, or the process or its token cannot be queried (that is treated
// as not blocked, so a failure never shows a false notice).
func Elevated() (elevated, known bool) {
	selfOnce.Do(func() { selfLevel, selfOK = tokenLevel(windows.GetCurrentProcessToken()) })
	if !selfOK {
		return false, false
	}
	level, ok := foregroundLevel()
	if !ok {
		return false, false
	}
	return level > selfLevel, true
}

// mediumLevel is the medium integrity level (SECURITY_MANDATORY_MEDIUM_RID): the level of the signed-in user's
// ordinary programs, and of the user helper.
const mediumLevel = 0x2000

// AboveMedium reports whether the foreground window's process has an integrity level above medium: an elevated
// program, whose windows UIPI protects from the user helper's input (decision D25). The secure desktop helper (System
// integrity) calls it on its injection thread, attached to the input desktop. known is false when it cannot be told
// (no foreground window, or the process or its token cannot be queried); callers treat that as not elevated.
func AboveMedium() (elevated, known bool) {
	level, ok := foregroundLevel()
	if !ok {
		return false, false
	}
	return level > mediumLevel, true
}

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	procGetCursorPos     = user32.NewProc("GetCursorPos")
	procWindowFromPoint  = user32.NewProc("WindowFromPoint")
	procGetAncestor      = user32.NewProc("GetAncestor")
	procGetAsyncKeyState = user32.NewProc("GetAsyncKeyState")
)

const gaRoot = 2 // GA_ROOT

// heldKeys are the virtual keys of the mouse buttons (VK_LBUTTON, VK_RBUTTON, VK_MBUTTON, VK_XBUTTON1, VK_XBUTTON2) and
// of the modifier keys (left and right Shift, Ctrl, Alt, Windows).
var heldKeys = [...]uintptr{0x01, 0x02, 0x04, 0x05, 0x06, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5, 0x5B, 0x5C}

// Held reports whether a mouse button or a modifier key is held down (on the input desktop the calling thread is
// attached to).
func Held() bool {
	for _, vk := range heldKeys {
		if r, _, _ := procGetAsyncKeyState.Call(vk); r&0x8000 != 0 {
			return true
		}
	}
	return false
}

// UnderCursorAboveMedium reports whether the top-level window under the mouse cursor belongs to a process with an
// integrity level above medium. A click goes to the window under the cursor, not to the foreground one, so a click on
// an elevated window behind an ordinary one is also input UIPI drops from the user helper (decision D25). Called like
// AboveMedium, on a thread attached to the input desktop.
func UnderCursorAboveMedium() (elevated, known bool) {
	var pt struct{ X, Y int32 }
	if r, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); r == 0 {
		return false, false
	}
	var hwnd uintptr
	if unsafe.Sizeof(uintptr(0)) == 8 {
		// the POINT is passed by value: both coordinates in one 64-bit argument
		hwnd, _, _ = procWindowFromPoint.Call(uintptr(uint32(pt.X)) | uintptr(uint32(pt.Y))<<32)
	} else {
		hwnd, _, _ = procWindowFromPoint.Call(uintptr(pt.X), uintptr(pt.Y))
	}
	if hwnd == 0 {
		return false, false
	}
	root, _, _ := procGetAncestor.Call(hwnd, gaRoot)
	if root != 0 {
		hwnd = root
	}
	level, ok := windowLevel(windows.HWND(hwnd))
	if !ok {
		return false, false
	}
	return level > mediumLevel, true
}

// foregroundLevel returns the integrity level of the foreground window's process.
func foregroundLevel() (uint32, bool) {
	return windowLevel(windows.GetForegroundWindow())
}

// windowLevel returns the integrity level of a window's process.
func windowLevel(hwnd windows.HWND) (uint32, bool) {
	if hwnd == 0 {
		return 0, false
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err != nil || pid == 0 {
		return 0, false
	}
	// PROCESS_QUERY_LIMITED_INFORMATION is granted for elevated processes of the same user (and to SYSTEM)
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, false
	}
	defer windows.CloseHandle(p)
	var tok windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &tok); err != nil {
		return 0, false
	}
	defer tok.Close()
	return tokenLevel(tok)
}

// tokenLevel returns the integrity level of a token (the last sub-authority of its mandatory label, e.g. 0x2000
// medium, 0x3000 high).
func tokenLevel(tok windows.Token) (uint32, bool) {
	var n uint32
	_ = windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, nil, 0, &n)
	if n < uint32(unsafe.Sizeof(windows.Tokenmandatorylabel{})) {
		return 0, false
	}
	buf := make([]byte, n)
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], n, &n); err != nil {
		return 0, false
	}
	sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid
	if sid == nil || !sid.IsValid() || sid.SubAuthorityCount() == 0 {
		return 0, false
	}
	return sid.SubAuthority(uint32(sid.SubAuthorityCount()) - 1), true
}
