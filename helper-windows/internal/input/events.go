// Package input converts IPC input (MOTION, BUTTON, WHEEL, KEY, TEXT, release_all) into SendInput events
// (docs/HELPER-WINDOWS.md sections 4 and 5).
//
// Everything that decides which events to send is a pure function on a portable description of SendInput's INPUT
// (Event), so it is tested on every operating system; only sendinput_windows.go calls the system.
// The injector tracks the keys and buttons it pressed and has not released, and releases them all on release_all, on
// a desktop switch and on IPC disconnect (docs/IPC.md chapter 6).
package input

import (
	"math"
)

// SendInput flags (winuser.h).
const (
	MouseMove       = 0x0001
	MouseLeftDown   = 0x0002
	MouseLeftUp     = 0x0004
	MouseRightDown  = 0x0008
	MouseRightUp    = 0x0010
	MouseMiddleDown = 0x0020
	MouseMiddleUp   = 0x0040
	MouseXDown      = 0x0080
	MouseXUp        = 0x0100
	MouseWheel      = 0x0800
	MouseHWheel     = 0x1000
	MouseVirtualDsk = 0x4000
	MouseAbsolute   = 0x8000

	KeyExtended = 0x0001
	KeyUp       = 0x0002
	KeyUnicode  = 0x0004
	KeyScanCode = 0x0008

	XButton1 = 0x0001 // back
	XButton2 = 0x0002 // forward

	// WheelDelta is one wheel notch on Windows, the same unit as IPC WHEEL
	WheelDelta = 120
)

// Event is one INPUT for SendInput: a mouse event (Mouse true: DX, DY, Data, Flags) or a keyboard event (Scan, Flags;
// wVk is always 0 because keys are sent by scan code or as Unicode).
type Event struct {
	Mouse  bool
	DX, DY int32
	Data   uint32 // mouseData: wheel delta (signed, as two's complement) or XBUTTON1/2
	Scan   uint16 // wScan: a scan code, or a UTF-16 code unit with KeyUnicode
	Flags  uint32
}

// Unicode reports whether e is a keyboard event that types a UTF-16 code unit (KEYEVENTF_UNICODE). Mouse events use
// the same Flags field with other meanings (MOUSEEVENTF_LEFTUP has the value of KEYEVENTF_UNICODE), so Mouse is
// checked first.
func (e Event) Unicode() bool { return !e.Mouse && e.Flags&KeyUnicode != 0 }

// HasUnicode reports whether any event in ev is a Unicode keyboard event (see Event.Unicode).
func HasUnicode(ev []Event) bool {
	for _, e := range ev {
		if e.Unicode() {
			return true
		}
	}
	return false
}

// releaseMouse are the mouse flags a release may carry: an absolute move to the place of the release and button ups.
const releaseMouse = MouseMove | MouseAbsolute | MouseVirtualDsk | MouseLeftUp | MouseRightUp | MouseMiddleUp | MouseXUp

// OnlyReleases reports whether ev releases at least one key or button (scan-code key ups, button ups) and does nothing
// else but the moves to where the releases happen: nothing in it presses, types, scrolls or clicks. Moves alone are not
// releases.
func OnlyReleases(ev []Event) bool {
	released := false
	for _, e := range ev {
		if e.Mouse {
			up := e.Flags&(MouseLeftUp|MouseRightUp|MouseMiddleUp|MouseXUp) != 0
			if e.Flags&^releaseMouse != 0 || (!up && e.Flags&MouseMove == 0) {
				return false
			}
			released = released || up
		} else if e.Flags&KeyUp == 0 || e.Unicode() {
			return false
		} else {
			released = true
		}
	}
	return released
}

// Rect is a rectangle in virtual-desktop pixels.
type Rect struct {
	Left, Top     int
	Width, Height int
}

// Valid reports whether r has a positive size.
func (r Rect) Valid() bool { return r.Width > 0 && r.Height > 0 }

// ToVirtualDesk maps normalized coordinates (0..1) of the captured monitor mon to the absolute coordinates SendInput
// takes with MOUSEEVENTF_ABSOLUTE | MOUSEEVENTF_VIRTUALDESK (0..65535 over the virtual desktop virt). Values outside
// 0..1 (and NaN) are clamped to the monitor's edges.
func ToVirtualDesk(x, y float32, mon, virt Rect) (int32, int32) {
	px := mon.Left + scale(x, mon.Width)
	py := mon.Top + scale(y, mon.Height)
	return absCoord(px, virt.Left, virt.Width), absCoord(py, virt.Top, virt.Height)
}

// scale converts a normalized coordinate to a pixel offset in 0..n-1.
func scale(v float32, n int) int {
	if n < 1 {
		return 0
	}
	f := float64(v) * float64(n)
	if math.IsNaN(f) || f < 0 {
		return 0
	}
	return min(int(f), n-1)
}

// absCoord maps pixel p of an axis that starts at origin and has size pixels onto 0..65535 (rounded to nearest).
func absCoord(p, origin, size int) int32 {
	if size <= 1 {
		return 0
	}
	off := min(max(p-origin, 0), size-1)
	return int32((int64(off)*65535 + int64(size-1)/2) / int64(size-1))
}

// moveEvent is an absolute move to (x, y) on the captured monitor.
func moveEvent(x, y float32, mon, virt Rect) Event {
	ax, ay := ToVirtualDesk(x, y, mon, virt)
	return Event{Mouse: true, DX: ax, DY: ay, Flags: MouseMove | MouseAbsolute | MouseVirtualDsk}
}

// buttonFlags are the down/up flags and mouseData of each IPC button bit (W3C PointerEvent.buttons order).
var buttonFlags = [5]struct {
	down, up uint32
	data     uint32
	name     string
}{
	{MouseLeftDown, MouseLeftUp, 0, "left"},
	{MouseRightDown, MouseRightUp, 0, "right"},
	{MouseMiddleDown, MouseMiddleUp, 0, "middle"},
	{MouseXDown, MouseXUp, XButton1, "back"},
	{MouseXDown, MouseXUp, XButton2, "forward"},
}

// buttonEvents returns the events that change the pressed buttons from prev to next (one event per changed button,
// presses and releases in bit order).
func buttonEvents(prev, next uint8) []Event {
	var out []Event
	for i, b := range buttonFlags {
		bit := uint8(1) << i
		if prev&bit == next&bit {
			continue
		}
		f := b.up
		if next&bit != 0 {
			f = b.down
		}
		out = append(out, Event{Mouse: true, Data: b.data, Flags: f})
	}
	return out
}

// wheelEvents converts an IPC wheel amount (positive is right / down, 120 per notch) to wheel events. Windows' vertical
// wheel is positive away from the user (up), so the vertical sign is inverted; the horizontal wheel is positive to the
// right, as in IPC.
func wheelEvents(dx, dy int16) []Event {
	var out []Event
	if dy != 0 {
		out = append(out, Event{Mouse: true, Data: uint32(int32(-int32(dy))), Flags: MouseWheel})
	}
	if dx != 0 {
		out = append(out, Event{Mouse: true, Data: uint32(int32(dx)), Flags: MouseHWheel})
	}
	return out
}
