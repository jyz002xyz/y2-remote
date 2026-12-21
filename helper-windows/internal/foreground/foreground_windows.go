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

// foregroundLevel returns the integrity level of the foreground window's process.
func foregroundLevel() (uint32, bool) {
	hwnd := windows.GetForegroundWindow()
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
