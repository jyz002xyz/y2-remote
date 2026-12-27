package indicator

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	gdi32    = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procBeginPaint        = user32.NewProc("BeginPaint")
	procCreateWindowEx    = user32.NewProc("CreateWindowExW")
	procDefWindowProc     = user32.NewProc("DefWindowProcW")
	procDestroyWindow     = user32.NewProc("DestroyWindow")
	procDispatchMessage   = user32.NewProc("DispatchMessageW")
	procDrawText          = user32.NewProc("DrawTextW")
	procEnableWindow      = user32.NewProc("EnableWindow")
	procEndPaint          = user32.NewProc("EndPaint")
	procGetClientRect     = user32.NewProc("GetClientRect")
	procGetDC             = user32.NewProc("GetDC")
	procGetDpiForWindow   = user32.NewProc("GetDpiForWindow")
	procGetMessage        = user32.NewProc("GetMessageW")
	procGetMonitorInfo    = user32.NewProc("GetMonitorInfoW")
	procGetWindowLongPtr  = user32.NewProc("GetWindowLongPtrW")
	procGetWindowRect     = user32.NewProc("GetWindowRect")
	procGetWindowRgnBox   = user32.NewProc("GetWindowRgnBox")
	procGetWindowText     = user32.NewProc("GetWindowTextW")
	procIsIconic          = user32.NewProc("IsIconic")
	procIsWindowVisible   = user32.NewProc("IsWindowVisible")
	procLoadCursor        = user32.NewProc("LoadCursorW")
	procMonitorFromRect   = user32.NewProc("MonitorFromRect")
	procPostMessage       = user32.NewProc("PostMessageW")
	procPostQuitMessage   = user32.NewProc("PostQuitMessage")
	procRegisterClassEx   = user32.NewProc("RegisterClassExW")
	procReleaseDC         = user32.NewProc("ReleaseDC")
	procSendMessage       = user32.NewProc("SendMessageW")
	procSetThreadDpi      = user32.NewProc("SetThreadDpiAwarenessContext")
	procSetWindowLongPtr  = user32.NewProc("SetWindowLongPtrW")
	procSetWindowPos      = user32.NewProc("SetWindowPos")
	procSetWindowRgn      = user32.NewProc("SetWindowRgn")
	procSetWindowText     = user32.NewProc("SetWindowTextW")
	procShowWindow        = user32.NewProc("ShowWindow")
	procSystemParamsDpi   = user32.NewProc("SystemParametersInfoForDpi")
	procTranslateMessage  = user32.NewProc("TranslateMessage")
	procCreateFont        = gdi32.NewProc("CreateFontIndirectW")
	procCreateSolidBrush  = gdi32.NewProc("CreateSolidBrush")
	procDeleteObject      = gdi32.NewProc("DeleteObject")
	procSelectObject      = gdi32.NewProc("SelectObject")
	procSetBkMode         = gdi32.NewProc("SetBkMode")
	procSetTextColor      = gdi32.NewProc("SetTextColor")
	procDwmGetAttribute   = dwmapi.NewProc("DwmGetWindowAttribute")
	procUserDefaultUILang = kernel32.NewProc("GetUserDefaultUILanguage")
)

const (
	wsPopup   = 0x80000000
	wsBorder  = 0x00800000
	wsChild   = 0x40000000
	wsVisible = 0x10000000

	wsExTopmost     = 0x00000008
	wsExTransparent = 0x00000020
	wsExToolWindow  = 0x00000080 // not in the taskbar, and probably on every virtual desktop
	wsExLayered     = 0x00080000
	wsExNoActivate  = 0x08000000 // clicking it does not take the focus away from the program in use
	exStyle         = wsExTopmost | wsExToolWindow | wsExNoActivate

	wmDestroy       = 0x0002
	wmPaint         = 0x000F
	wmClose         = 0x0010
	wmMouseActivate = 0x0021
	wmSetFont       = 0x0030
	wmPosChanging   = 0x0046 // WM_WINDOWPOSCHANGING
	wmNCHitTest     = 0x0084
	wmCommand       = 0x0111
	wmApp           = 0x8000

	swShowNoActivate = 4
	swpNoSize        = 0x0001
	swpNoMove        = 0x0002
	swpNoZOrder      = 0x0004
	swpNoActivate    = 0x0010
	swpShowWindow    = 0x0040

	htCaption    = 2
	maNoActivate = 3
	idStop       = 1

	monitorPrimary = 1

	dtSingleLine = 0x20
	dtVCenter    = 0x04
	dtCalcRect   = 0x400

	spiGetNonClientMetrics = 0x29
	dwmwaCloaked           = 14
	langJapanese           = 0x11

	background = 0x00202020 // 0x00BBGGRR
	dotColor   = 0x004040FF
	textColor  = 0x00FFFFFF
)

var (
	gwlExStyle     = ^uintptr(19)    // -20
	hwndTopmost    = ^uintptr(0)     // -1
	dpiPerMonitor2 = ^uintptr(3)     // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	openWait       = 2 * time.Second // for the window to open
	answerWait     = time.Second     // a window thread that does not answer for so long counts as a missing sign
)

type rect struct{ left, top, right, bottom int32 }

type point struct{ x, y int32 }

type wndClassEx struct {
	size, style                        uint32
	wndProc                            uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSm                             uintptr
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type paintStruct struct {
	hdc               uintptr
	erase             int32
	paint             rect
	restore, inUpdate int32
	reserved          [32]byte
}

type logFont struct {
	height, width, escapement, orientation, weight  int32
	italic, underline, strikeOut, charSet           byte
	outPrecision, clipPrecision, quality, pitchKind byte
	face                                            [32]uint16
}

type nonClientMetrics struct {
	size                                  uint32
	border, scrollWidth, scrollHeight     int32
	captionWidth, captionHeight           int32
	captionFont                           logFont
	smallCaptionWidth, smallCaptionHeight int32
	smallCaptionFont                      logFont
	menuWidth, menuHeight                 int32
	menuFont, statusFont, messageFont     logFont
	paddedBorder                          int32
}

type windowPos struct {
	hwnd, insertAfter uintptr
	x, y, cx, cy      int32
	flags             uint32
}

type monitorInfo struct {
	size          uint32
	monitor, work rect
	flags         uint32
}

// Window is the sign: a small window at the top of the primary monitor, above the other windows, that can be dragged
// to another place on that monitor. It lives on a locked OS thread of its own.
//
// It never leaves the primary monitor, not even while it is dragged: whoever uses a device has the mouse too, and could
// otherwise hold it outside the screen, or leave it on a monitor that is off.
type Window struct {
	hwnd, button uintptr
	onStop       func()
	work         chan func()
	done         chan struct{}
	closing      atomic.Bool
	texts        signTexts

	// used on the window's thread only
	font, brush   uintptr
	dpi           uint32
	width, height int32
	textRight     int32
	placed        bool
}

var (
	classOnce sync.Once
	classErr  error
	windowsMu sync.Mutex
	windowOf  = map[uintptr]*Window{}
)

func utf16(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

// Open creates the sign; the first Check puts it on the screen. onStop is called, on the window's thread, when the button
// is pressed; it must not block, and must not call Check or Close.
func Open(onStop func()) (*Window, error) {
	lang, _, _ := procUserDefaultUILang.Call()
	w := &Window{onStop: onStop, work: make(chan func(), 4), done: make(chan struct{}), texts: texts(lang&0x3ff == langJapanese)}
	ready := make(chan error, 1)
	go w.loop(ready)
	select {
	case err := <-ready:
		if err != nil {
			return nil, err
		}
	case <-time.After(openWait):
		go func() { // a window that comes too late is taken away again
			if <-ready == nil {
				w.Close()
			}
		}()
		return nil, errors.New("the sign did not open in time")
	}
	return w, nil
}

// do runs f on the window's thread.
func (w *Window) do(f func() error) error {
	res := make(chan error, 1)
	select {
	case w.work <- func() { res <- f() }:
	default:
		return errors.New("the sign does not respond")
	}
	_, _, _ = procPostMessage.Call(w.hwnd, wmApp, 0, 0)
	select {
	case err := <-res:
		return err
	case <-w.done:
		return errors.New("the sign was closed")
	case <-time.After(answerWait):
		return errors.New("the sign does not respond")
	}
}

// Check puts the window back above the others, on the monitor, visible and in its own style, whatever changed that.
func (w *Window) Check() (repaired bool, err error) {
	var r atomic.Bool // check may still run after do gave up waiting
	err = w.do(func() error {
		repaired, err := w.check()
		r.Store(repaired)
		return err
	})
	return r.Load() && err == nil, err
}

// Close removes the window. If its thread does not answer now, the window goes as soon as it does.
func (w *Window) Close() {
	select {
	case <-w.done:
		return // its handle may belong to another window by now
	default:
	}
	w.closing.Store(true)
	_, _, _ = procPostMessage.Call(w.hwnd, wmApp, 0, 0)
	select {
	case <-w.done:
	case <-time.After(answerWait):
	}
}

func (w *Window) loop(ready chan<- error) {
	runtime.LockOSThread() // not unlocked: the thread ends with the goroutine, and with it its DPI context
	defer close(w.done)
	_, _, _ = procSetThreadDpi.Call(dpiPerMonitor2)
	class := utf16("y2-remote-sharing-sign")
	classOnce.Do(func() {
		arrow, _, _ := procLoadCursor.Call(0, 32512) // IDC_ARROW
		wc := wndClassEx{wndProc: windows.NewCallback(wndProc), className: class, cursor: arrow}
		wc.size = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			classErr = fmt.Errorf("RegisterClassEx: %w", err)
		}
	})
	if classErr != nil {
		ready <- classErr
		return
	}
	hwnd, _, err := procCreateWindowEx.Call(exStyle, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(utf16(w.texts.Title))),
		wsPopup|wsBorder, 0, 0, 10, 10, 0, 0, 0, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("CreateWindowEx: %w", err)
		return
	}
	w.hwnd = hwnd
	w.brush, _, _ = procCreateSolidBrush.Call(background)
	windowsMu.Lock()
	windowOf[hwnd] = w
	windowsMu.Unlock()
	defer func() {
		windowsMu.Lock()
		delete(windowOf, hwnd)
		windowsMu.Unlock()
		_, _, _ = procDeleteObject.Call(w.brush)
		_, _, _ = procDeleteObject.Call(w.font)
	}()
	w.button, _, err = procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(utf16("BUTTON"))), uintptr(unsafe.Pointer(utf16(w.texts.Stop))),
		wsChild|wsVisible, 0, 0, 10, 10, hwnd, idStop, 0, 0)
	if w.button == 0 {
		_, _, _ = procDestroyWindow.Call(hwnd)
		ready <- fmt.Errorf("CreateWindowEx (button): %w", err)
		return
	}
	ready <- nil
	var m msg
	for {
		if r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		_, _, _ = procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func wndProc(hwnd uintptr, m uint32, wp, lp uintptr) uintptr {
	windowsMu.Lock()
	w := windowOf[hwnd]
	windowsMu.Unlock()
	if w != nil {
		switch m {
		case wmApp:
			if w.closing.Load() {
				_, _, _ = procDestroyWindow.Call(hwnd)
				return 0
			}
			for {
				select {
				case f := <-w.work:
					f()
					continue
				default:
				}
				return 0
			}
		case wmCommand:
			if wp&0xffff == idStop && wp>>16 == 0 { // BN_CLICKED
				w.onStop()
			}
			return 0
		case wmClose:
			return 0 // another program asks the window to close: the sign stays as long as the screen is shared
		case wmDestroy:
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		case wmNCHitTest:
			return htCaption // everything but the button drags the window
		case wmMouseActivate:
			return maNoActivate
		case wmPosChanging:
			w.keepIn(*(**windowPos)(unsafe.Pointer(&lp)))
			return 0
		case wmPaint:
			w.paint()
			return 0
		}
	}
	r, _, _ := procDefWindowProc.Call(hwnd, uintptr(m), wp, lp)
	return r
}

func (w *Window) paint() {
	var ps paintStruct
	dc, _, _ := procBeginPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return
	}
	defer func() { _, _, _ = procEndPaint.Call(w.hwnd, uintptr(unsafe.Pointer(&ps))) }()
	var r rect
	_, _, _ = procGetClientRect.Call(w.hwnd, uintptr(unsafe.Pointer(&r)))
	_, _, _ = user32.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&r)), w.brush)
	_, _, _ = procSetBkMode.Call(dc, 1) // TRANSPARENT
	old, _, _ := procSelectObject.Call(dc, w.font)
	r.left = w.scale(10)
	_, _, _ = procSetTextColor.Call(dc, dotColor)
	w.draw(dc, dot, &r, dtSingleLine|dtVCenter)
	r.left += w.textWidth(dc, dot)
	_, _, _ = procSetTextColor.Call(dc, textColor)
	w.draw(dc, w.texts.Shared, &r, dtSingleLine|dtVCenter)
	_, _, _ = procSelectObject.Call(dc, old)
}

const dot = "● "

func (w *Window) draw(dc uintptr, s string, r *rect, flags uintptr) {
	_, _, _ = procDrawText.Call(dc, uintptr(unsafe.Pointer(utf16(s))), ^uintptr(0), uintptr(unsafe.Pointer(r)), flags)
}

func (w *Window) textWidth(dc uintptr, s string) int32 {
	var r rect
	w.draw(dc, s, &r, dtSingleLine|dtCalcRect)
	return r.right
}

func (w *Window) scale(px int32) int32 { return px * int32(w.dpi) / 96 }

// layout sizes the window for the monitor's scale, in the font that Windows uses for messages.
func (w *Window) layout(dpi uint32) error {
	w.dpi = dpi
	var m nonClientMetrics
	m.size = uint32(unsafe.Sizeof(m))
	if r, _, err := procSystemParamsDpi.Call(spiGetNonClientMetrics, uintptr(m.size), uintptr(unsafe.Pointer(&m)), 0, uintptr(dpi)); r == 0 {
		return fmt.Errorf("SystemParametersInfoForDpi: %w", err)
	}
	font, _, _ := procCreateFont.Call(uintptr(unsafe.Pointer(&m.messageFont)))
	if font == 0 {
		return errors.New("cannot create the font of the sign")
	}
	old := w.font
	w.font = font
	_, _, _ = procSendMessage.Call(w.button, wmSetFont, font, 1)
	_, _, _ = procDeleteObject.Call(old)
	dc, _, _ := procGetDC.Call(w.hwnd)
	if dc == 0 {
		return errors.New("GetDC failed")
	}
	prev, _, _ := procSelectObject.Call(dc, font)
	text := w.textWidth(dc, dot) + w.textWidth(dc, w.texts.Shared)
	stop := w.textWidth(dc, w.texts.Stop) + w.scale(24)
	_, _, _ = procSelectObject.Call(dc, prev)
	_, _, _ = procReleaseDC.Call(w.hwnd, dc)
	w.height = w.scale(38)
	w.width = w.scale(10) + text + w.scale(12) + stop + w.scale(6)
	_, _, _ = procSetWindowPos.Call(w.button, 0, uintptr(w.width-stop-w.scale(8)), uintptr(w.scale(5)), uintptr(stop),
		uintptr(w.height-w.scale(12)), swpNoZOrder|swpNoActivate)
	return nil
}

// check is Check on the window's thread.
func (w *Window) check() (repaired bool, err error) {
	ex, _, _ := procGetWindowLongPtr.Call(w.hwnd, gwlExStyle)
	repaired = !w.visible() || ex&wsExTopmost == 0
	if ex&(wsExLayered|wsExTransparent) != 0 {
		_, _, _ = procSetWindowLongPtr.Call(w.hwnd, gwlExStyle, exStyle)
		repaired = true
	}
	var r rect
	if kind, _, _ := procGetWindowRgnBox.Call(w.hwnd, uintptr(unsafe.Pointer(&r))); kind != 0 { // a shape cut out of it
		_, _, _ = procSetWindowRgn.Call(w.hwnd, 0, 1)
		repaired = true
	}
	moved, err := w.place()
	if err != nil {
		return false, err
	}
	// The button could have been switched off, hidden or renamed. The text next to it is painted from memory
	off, _, _ := procEnableWindow.Call(w.hwnd, 1) // "was it disabled"
	buttonOff, _, _ := procEnableWindow.Call(w.button, 1)
	buttonShown, _, _ := procShowWindow.Call(w.button, swShowNoActivate) // "was it visible"
	if moved || off != 0 || buttonOff != 0 || buttonShown == 0 {
		repaired = true
	}
	var buf [64]uint16
	_, _, _ = procGetWindowText.Call(w.button, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if windows.UTF16ToString(buf[:]) != w.texts.Stop {
		_, _, _ = procSetWindowText.Call(w.button, uintptr(unsafe.Pointer(utf16(w.texts.Stop))))
		repaired = true
	}
	if i, _, _ := procIsIconic.Call(w.hwnd); i != 0 {
		_, _, _ = procShowWindow.Call(w.hwnd, swShowNoActivate)
	}
	// Not ShowWindow, whose first call can be overridden by whoever started the process
	_, _, _ = procSetWindowPos.Call(w.hwnd, hwndTopmost, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpShowWindow)
	if !w.visible() {
		return false, errors.New("the sign cannot be shown")
	}
	var cloaked uint32
	if hr, _, _ := procDwmGetAttribute.Call(w.hwnd, dwmwaCloaked, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked)); hr == 0 && cloaked != 0 {
		return false, fmt.Errorf("the sign is kept off the screen by the system (%d)", cloaked)
	}
	return repaired, nil
}

func (w *Window) visible() bool {
	v, _, _ := procIsWindowVisible.Call(w.hwnd)
	i, _, _ := procIsIconic.Call(w.hwnd)
	return v != 0 && i == 0
}

// place gives the window its size and keeps all of it on the primary monitor: first at the top, then wherever it was
// dragged to. moved: it was somewhere else, or had another size.
func (w *Window) place() (moved bool, err error) {
	if dpi, _, _ := procGetDpiForWindow.Call(w.hwnd); dpi != 0 && uint32(dpi) != w.dpi {
		if err := w.layout(uint32(dpi)); err != nil {
			return false, err
		}
	}
	var r rect
	if ok, _, err := procGetWindowRect.Call(w.hwnd, uintptr(unsafe.Pointer(&r))); ok == 0 {
		return false, fmt.Errorf("GetWindowRect: %w", err)
	}
	mi, err := primaryMonitor()
	if err != nil {
		return false, err
	}
	x, y := r.left, r.top
	if !w.placed {
		x, y = (mi.work.left+mi.work.right-w.width)/2, mi.work.top
	}
	x, y = w.clamp(mi, x, y)
	if want := (rect{x, y, x + w.width, y + w.height}); r != want {
		if ok, _, err := procSetWindowPos.Call(w.hwnd, 0, uintptr(x), uintptr(y), uintptr(w.width), uintptr(w.height), swpNoZOrder|swpNoActivate); ok == 0 {
			return false, fmt.Errorf("SetWindowPos: %w", err)
		}
		moved = true
	}
	w.placed = true
	return moved, nil
}

func primaryMonitor() (monitorInfo, error) {
	mon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&rect{})), monitorPrimary)
	mi := monitorInfo{size: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, err := procGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		return mi, fmt.Errorf("GetMonitorInfo: %w", err)
	}
	return mi, nil
}

// clamp is the place nearest to x, y where all of the window is on the monitor.
func (w *Window) clamp(mi monitorInfo, x, y int32) (int32, int32) {
	return max(mi.monitor.left, min(x, mi.monitor.right-w.width)), max(mi.monitor.top, min(y, mi.monitor.bottom-w.height))
}

// keepIn corrects a move before it happens (WM_WINDOWPOSCHANGING), also every step of a drag.
func (w *Window) keepIn(p *windowPos) {
	if !w.placed || p == nil {
		return
	}
	if p.flags&swpNoSize == 0 {
		p.cx, p.cy = w.width, w.height
	}
	if p.flags&swpNoMove == 0 {
		if mi, err := primaryMonitor(); err == nil {
			p.x, p.y = w.clamp(mi, p.x, p.y)
		}
	}
}
