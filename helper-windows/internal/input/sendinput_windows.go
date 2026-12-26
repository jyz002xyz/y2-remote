//go:build windows && (amd64 || arm64)

package input

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32               = windows.NewLazySystemDLL("user32.dll")
	procSendInput        = user32.NewProc("SendInput")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procGetKeyState      = user32.NewProc("GetKeyState")
)

const (
	inputMouse    = 0
	inputKeyboard = 1

	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCXScreen        = 0
	smCYScreen        = 1

	vkCapital = 0x14
)

// rawMouse and rawKey are INPUT with MOUSEINPUT / KEYBDINPUT on 64-bit Windows (40 bytes each).
type rawMouse struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type rawKey struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	extra uintptr
	_     [8]byte
}

// The layouts must match sizeof(INPUT) on 64-bit Windows.
var (
	_ [40 - unsafe.Sizeof(rawMouse{})]byte
	_ [unsafe.Sizeof(rawMouse{}) - 40]byte
	_ [40 - unsafe.Sizeof(rawKey{})]byte
	_ [unsafe.Sizeof(rawKey{}) - 40]byte
)

// SystemSender injects with SendInput into the desktop of the calling thread. Under the secure helper, calls must run
// on the OS thread that was switched to the input desktop (internal/desktop).
type SystemSender struct{}

// ErrBlocked means SendInput inserted fewer events than given, because the thread's desktop is not the input desktop any
// more (the lock screen or a UAC prompt). Input for an elevated window is dropped without an error (UIPI;
// docs/HELPER-WINDOWS.md D9).
var ErrBlocked = fmt.Errorf("SendInput did not insert all events: %w", ErrNotNow)

// Send converts the events to INPUT structures and injects them in one call.
func (SystemSender) Send(events []Event) error {
	if len(events) == 0 {
		return nil
	}
	buf := make([]rawKey, len(events)) // rawKey and rawMouse have the same size
	for i, e := range events {
		if e.Mouse {
			m := (*rawMouse)(unsafe.Pointer(&buf[i]))
			*m = rawMouse{typ: inputMouse, dx: e.DX, dy: e.DY, mouseData: e.Data, flags: e.Flags}
		} else {
			buf[i] = rawKey{typ: inputKeyboard, scan: e.Scan, flags: e.Flags}
		}
	}
	n, _, err := procSendInput.Call(uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), unsafe.Sizeof(buf[0]))
	clear(buf) // secure input: do not leave scan codes in memory longer than needed
	if int(n) != len(events) {
		return fmt.Errorf("%w (%d of %d): %v", ErrBlocked, n, len(events), err)
	}
	return nil
}

func metric(i uintptr) int {
	r, _, _ := procGetSystemMetrics.Call(i)
	return int(int32(r))
}

// Screens returns the primary monitor (origin 0,0) and the virtual desktop.
func (SystemSender) Screens() (Rect, Rect, error) {
	primary := Rect{Width: metric(smCXScreen), Height: metric(smCYScreen)}
	virt := Rect{Left: metric(smXVirtualScreen), Top: metric(smYVirtualScreen), Width: metric(smCXVirtualScreen), Height: metric(smCYVirtualScreen)}
	if !primary.Valid() || !virt.Valid() {
		return Rect{}, Rect{}, errors.New("cannot read the screen size (no interactive desktop?)")
	}
	return primary, virt, nil
}

// CapsLock reports whether Caps Lock is on (the toggle bit of GetKeyState).
func (SystemSender) CapsLock() bool {
	r, _, _ := procGetKeyState.Call(vkCapital)
	return r&1 != 0
}
