package indicator

import (
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
)

func openSign(t *testing.T) (*Window, *atomic.Int32) {
	t.Helper()
	var stops atomic.Int32
	w, err := Open(func() { stops.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	if err := w.Check(); err != nil {
		t.Fatal(err)
	}
	return w, &stops
}

func windowRect(w *Window) rect {
	var r rect
	_, _, _ = procGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func exStyleOf(w *Window) uintptr {
	ex, _, _ := procGetWindowLongPtr.Call(w.hwnd, gwlExStyle)
	return ex
}

func TestWindowShown(t *testing.T) {
	w, stops := openSign(t)
	r := windowRect(w)
	if !w.visible() || r.right-r.left < 100 || r.bottom-r.top < 20 {
		t.Fatalf("visible %v, %+v", w.visible(), r)
	}
	if ex := exStyleOf(w); ex&exStyle != exStyle {
		t.Fatalf("style %#x", ex)
	}
	if stops.Load() != 0 {
		t.Fatal("stopped by itself")
	}
}

// The button stops, once for each press. Asking the window to close does nothing.
func TestWindowButton(t *testing.T) {
	const bmClick = 0x00F5
	w, stops := openSign(t)
	_, _, _ = procSendMessage.Call(w.hwnd, wmClose, 0, 0)
	if err := w.Check(); err != nil || stops.Load() != 0 {
		t.Fatalf("after WM_CLOSE: %v, %d stops", err, stops.Load())
	}
	_, _, _ = procPostMessage.Call(w.hwnd, wmCommand, idStop, w.button) // what a click of the button sends
	for deadline := time.Now().Add(2 * time.Second); stops.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if stops.Load() != 1 {
		t.Fatalf("%d stops", stops.Load())
	}
	_, _, _ = procSendMessage.Call(w.button, bmClick, 0, 0)
	if stops.Load() != 2 {
		t.Fatalf("%d stops after a click of the button", stops.Load())
	}
}

// What another program of the same user can do to the window is undone by the next Check.
func TestWindowPutRight(t *testing.T) {
	w, _ := openSign(t)
	at := windowRect(w)
	createRgn := gdi32.NewProc("CreateRectRgn")
	for name, spoil := range map[string]func(){
		"hidden":         func() { _, _, _ = procShowWindow.Call(w.hwnd, 0) },
		"minimized":      func() { _, _, _ = procShowWindow.Call(w.hwnd, 6) },
		"off the screen": func() { _, _, _ = procSetWindowPos.Call(w.hwnd, 0, ^uintptr(9999), 0, 0, 0, swpNoSize|swpNoZOrder) },
		"tiny":           func() { _, _, _ = procSetWindowPos.Call(w.hwnd, 0, 0, 0, 1, 1, swpNoMove|swpNoZOrder) },
		"not topmost":    func() { _, _, _ = procSetWindowPos.Call(w.hwnd, ^uintptr(1), 0, 0, 0, 0, swpNoMove|swpNoSize) },
		"see-through": func() {
			_, _, _ = procSetWindowLongPtr.Call(w.hwnd, gwlExStyle, exStyle|wsExLayered|wsExTransparent)
		},
		"cut": func() {
			rgn, _, _ := createRgn.Call(0, 0, 1, 1)
			_, _, _ = procSetWindowRgn.Call(w.hwnd, rgn, 1)
		},
		"button off":     func() { _, _, _ = procEnableWindow.Call(w.button, 0) },
		"button hidden":  func() { _, _, _ = procShowWindow.Call(w.button, 0) },
		"button renamed": func() { _, _, _ = procSetWindowText.Call(w.button, uintptr(unsafe.Pointer(utf16("OK")))) },
	} {
		t.Run(name, func(t *testing.T) {
			spoil()
			if err := w.Check(); err != nil {
				t.Fatal(err)
			}
			var box rect
			region, _, _ := procGetWindowRgnBox.Call(w.hwnd, uintptr(unsafe.Pointer(&box)))
			r, ex := windowRect(w), exStyleOf(w)
			if !w.visible() || r.right-r.left != at.right-at.left || r.bottom-r.top != at.bottom-at.top || r.left < 0 ||
				ex&wsExTopmost == 0 || ex&(wsExLayered|wsExTransparent) != 0 || region != 0 {
				t.Errorf("visible %v, %+v (was %+v), style %#x, region %d", w.visible(), r, at, ex, region)
			}
			var buf [64]uint16
			_, _, _ = procGetWindowText.Call(w.button, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
			shown, _, _ := procIsWindowVisible.Call(w.button)
			on, _, _ := user32.NewProc("IsWindowEnabled").Call(w.button)
			if shown == 0 || on == 0 || utf16String(buf[:]) != w.texts.Stop {
				t.Errorf("button shown %d, enabled %d, %q", shown, on, utf16String(buf[:]))
			}
		})
	}
}

// A window that is gone cannot be put right: sharing has to stop.
func TestWindowGone(t *testing.T) {
	w, _ := openSign(t)
	w.Close()
	if err := w.Check(); err == nil {
		t.Fatal("a closed sign passes the check")
	}
	w.Close() // harmless
	again, _ := openSign(t)
	if !again.visible() {
		t.Fatal("cannot be opened again")
	}
}

func utf16String(b []uint16) string {
	r := make([]rune, 0, len(b))
	for _, c := range b {
		if c == 0 {
			break
		}
		r = append(r, rune(c))
	}
	return string(r)
}
