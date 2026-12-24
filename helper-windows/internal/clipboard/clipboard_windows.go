//go:build windows

package clipboard

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32                            = windows.NewLazySystemDLL("user32.dll")
	kernel32                          = windows.NewLazySystemDLL("kernel32.dll")
	procOpenClipboard                 = user32.NewProc("OpenClipboard")
	procCloseClipboard                = user32.NewProc("CloseClipboard")
	procEmptyClipboard                = user32.NewProc("EmptyClipboard")
	procGetClipboardData              = user32.NewProc("GetClipboardData")
	procSetClipboardData              = user32.NewProc("SetClipboardData")
	procIsClipboardFormatAvailable    = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormat       = user32.NewProc("RegisterClipboardFormatW")
	procGetClipboardSequenceNumber    = user32.NewProc("GetClipboardSequenceNumber")
	procAddClipboardFormatListener    = user32.NewProc("AddClipboardFormatListener")
	procRemoveClipboardFormatListener = user32.NewProc("RemoveClipboardFormatListener")
	procRegisterClassEx               = user32.NewProc("RegisterClassExW")
	procCreateWindowEx                = user32.NewProc("CreateWindowExW")
	procDestroyWindow                 = user32.NewProc("DestroyWindow")
	procDefWindowProc                 = user32.NewProc("DefWindowProcW")
	procGetMessage                    = user32.NewProc("GetMessageW")
	procDispatchMessage               = user32.NewProc("DispatchMessageW")
	procPostMessage                   = user32.NewProc("PostMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procGlobalAlloc                   = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                    = kernel32.NewProc("GlobalFree")
	procGlobalLock                    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock                  = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                    = kernel32.NewProc("GlobalSize")
)

const (
	cfUnicodeText = 13
	cfHDROP       = 15

	gmemMoveable = 0x0002

	wmClipboardUpdate = 0x031D
	wmApp             = 0x8000
	wmClose           = 0x0010
	hwndMessage       = ^uintptr(2) // (HWND)-3

	// openTries and openWait: another program may hold the clipboard open for a moment
	openTries = 10
	openWait  = 20 * time.Millisecond
)

// ErrBusy means the clipboard stayed open by another program.
var ErrBusy = errors.New("the clipboard is in use by another program")

// Win32 is the clipboard of the current window station. All clipboard calls run on one locked OS thread that owns a
// message-only window: the window is the clipboard owner of our writes (SetClipboardData fails without one) and
// receives WM_CLIPBOARDUPDATE.
type Win32 struct {
	hwnd     uintptr
	work     chan func()
	onChange func()
	done     chan struct{}

	fmtPNG, fmtOwn, fmtExclude, fmtHistory, fmtCloud uintptr

	mu         sync.Mutex
	lastSeq    uint32 // sequence number after our last write (0: none)
	lastShared bool   // the last write was content from clipboard sharing (not committed text)
}

var wndProcOnce sync.Once
var wndProcCB uintptr
var instances sync.Map // hwnd -> *Win32

// Open starts the clipboard thread. onChange is called (on the clipboard thread; it must not block) after every
// clipboard change, including our own writes. Close it by cancelling ctx.
func Open(ctx context.Context, onChange func()) (*Win32, error) {
	w := &Win32{work: make(chan func(), 16), onChange: onChange, done: make(chan struct{})}
	for _, f := range []struct {
		name string
		dst  *uintptr
	}{{FormatPNG, &w.fmtPNG}, {FormatOwn, &w.fmtOwn}, {FormatExclude, &w.fmtExclude}, {FormatHistory, &w.fmtHistory}, {FormatCloud, &w.fmtCloud}} {
		p, _ := windows.UTF16PtrFromString(f.name)
		r, _, err := procRegisterClipboardFormat.Call(uintptr(unsafe.Pointer(p)))
		if r == 0 {
			return nil, fmt.Errorf("RegisterClipboardFormat: %w", err)
		}
		*f.dst = r
	}
	ready := make(chan error, 1)
	go w.loop(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	go func() {
		<-ctx.Done()
		_, _, _ = procPostMessage.Call(w.hwnd, wmClose, 0, 0)
	}()
	return w, nil
}

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   windows.Handle
	icon       windows.Handle
	cursor     windows.Handle
	background windows.Handle
	menuName   *uint16
	className  *uint16
	iconSm     windows.Handle
}

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      [2]int32
	private uint32
}

func wndProc(hwnd uintptr, m uint32, wp, lp uintptr) uintptr {
	if v, ok := instances.Load(hwnd); ok {
		w := v.(*Win32)
		switch m {
		case wmClipboardUpdate:
			if w.onChange != nil {
				w.onChange()
			}
			return 0
		case wmApp:
			for {
				select {
				case f := <-w.work:
					f()
				default:
					return 0
				}
			}
		case wmClose:
			_, _, _ = procRemoveClipboardFormatListener.Call(hwnd)
			_, _, _ = procDestroyWindow.Call(hwnd)
			instances.Delete(hwnd)
			_, _, _ = procPostQuitMessage.Call(0)
			return 0
		}
	}
	r, _, _ := procDefWindowProc.Call(hwnd, uintptr(m), wp, lp)
	return r
}

func (w *Win32) loop(ready chan<- error) {
	runtime.LockOSThread()
	defer close(w.done)
	cls, _ := windows.UTF16PtrFromString("y2-remote-clipboard")
	var regErr error
	wndProcOnce.Do(func() {
		wndProcCB = windows.NewCallback(wndProc)
		wc := wndClassEx{wndProc: wndProcCB, className: cls}
		wc.size = uint32(unsafe.Sizeof(wc))
		if r, _, err := procRegisterClassEx.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
			regErr = fmt.Errorf("RegisterClassEx: %w", err)
		}
	})
	if regErr != nil {
		ready <- regErr
		return
	}
	hwnd, _, err := procCreateWindowEx.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 0, 0, hwndMessage, 0, 0, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("CreateWindowEx: %w", err)
		return
	}
	w.hwnd = hwnd
	instances.Store(hwnd, w)
	if r, _, err := procAddClipboardFormatListener.Call(hwnd); r == 0 {
		instances.Delete(hwnd)
		_, _, _ = procDestroyWindow.Call(hwnd)
		ready <- fmt.Errorf("AddClipboardFormatListener: %w", err)
		return
	}
	ready <- nil
	var m msg
	for {
		r, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			return
		}
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// do runs f on the clipboard thread and waits for it.
func (w *Win32) do(f func() error) error {
	errc := make(chan error, 1)
	select {
	case <-w.done:
		return errors.New("clipboard thread stopped")
	case w.work <- func() { errc <- f() }:
	}
	_, _, _ = procPostMessage.Call(w.hwnd, wmApp, 0, 0)
	select {
	case err := <-errc:
		return err
	case <-w.done:
		return errors.New("clipboard thread stopped")
	}
}

// open opens the clipboard with our window as the owner, retrying while another program holds it.
func (w *Win32) open() error {
	for i := 0; i < openTries; i++ {
		if r, _, _ := procOpenClipboard.Call(w.hwnd); r != 0 {
			return nil
		}
		time.Sleep(openWait)
	}
	return ErrBusy
}

func closeClipboard() { _, _, _ = procCloseClipboard.Call() }

func available(f uintptr) bool {
	r, _, _ := procIsClipboardFormatAvailable.Call(f)
	return r != 0
}

func sequence() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

// readGlobal copies the data of format f (at most max bytes; more is ErrTooLarge). Call with the clipboard open.
func readGlobal(f uintptr, max int) ([]byte, error) {
	h, _, _ := procGetClipboardData.Call(f)
	if h == 0 {
		return nil, ErrNone
	}
	size, _, _ := procGlobalSize.Call(h)
	if size == 0 {
		return nil, ErrNone
	}
	if size > uintptr(max) {
		return nil, ErrTooLarge
	}
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		return nil, fmt.Errorf("GlobalLock: %w", err)
	}
	defer procGlobalUnlock.Call(h)
	out := make([]byte, size)
	copy(out, unsafe.Slice((*byte)(ptr(p)), size))
	return out, nil
}

// ptr converts the address of locked global memory (returned by GlobalLock as an integer) to a pointer. The memory is
// not Go memory and does not move while it is locked.
func ptr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// setGlobal puts data on the clipboard as format f. Call with the clipboard open and emptied.
func setGlobal(f uintptr, data []byte) error {
	n := max(len(data), 1)
	h, _, err := procGlobalAlloc.Call(gmemMoveable, uintptr(n))
	if h == 0 {
		return fmt.Errorf("GlobalAlloc: %w", err)
	}
	p, _, err := procGlobalLock.Call(h)
	if p == 0 {
		_, _, _ = procGlobalFree.Call(h)
		return fmt.Errorf("GlobalLock: %w", err)
	}
	dst := unsafe.Slice((*byte)(ptr(p)), n)
	copy(dst, data)
	_, _, _ = procGlobalUnlock.Call(h)
	if r, _, err := procSetClipboardData.Call(f, h); r == 0 {
		_, _, _ = procGlobalFree.Call(h)
		return fmt.Errorf("SetClipboardData: %w", err)
	}
	return nil // the system owns h now
}

// Info returns the kinds on the clipboard and the markers, without reading the content.
func (w *Win32) Info() (Info, error) {
	var info Info
	err := w.do(func() error {
		if err := w.open(); err != nil {
			return err
		}
		defer closeClipboard()
		if available(cfUnicodeText) {
			info.Kinds = append(info.Kinds, KindText)
		}
		if available(w.fmtPNG) {
			info.Kinds = append(info.Kinds, KindImage)
		}
		if available(cfHDROP) {
			info.Kinds = append(info.Kinds, KindFile)
		}
		info.Own, info.Secret = w.classifyNow()
		return nil
	})
	return info, err
}

// classifyNow reads the markers of the content on the clipboard, which must be open.
func (w *Win32) classifyNow() (own, secret bool) {
	var history *uint32
	if available(w.fmtHistory) {
		if b, err := readGlobal(w.fmtHistory, 64); err == nil && len(b) >= 4 {
			v := binary.LittleEndian.Uint32(b)
			history = &v
		}
	}
	return Classify(available(w.fmtOwn), available(w.fmtExclude), history)
}

// secretNow reports whether the content is marked secret, with the clipboard open: it may have changed since Info.
func (w *Win32) secretNow() bool {
	_, secret := w.classifyNow()
	return secret
}

// ReadText reads CF_UNICODETEXT (at most maxBytes of UTF-8).
func (w *Win32) ReadText(maxBytes int) (string, error) {
	var s string
	err := w.do(func() error {
		if err := w.open(); err != nil {
			return err
		}
		defer closeClipboard()
		if w.secretNow() {
			return ErrNone
		}
		b, err := readGlobal(cfUnicodeText, 4*maxBytes+2)
		if err != nil {
			return err
		}
		s, err = DecodeText(b, maxBytes)
		clear(b)
		return err
	})
	return s, err
}

// ReadPNG reads the registered "PNG" format (at most maxBytes; the caller checks the PNG signature and size).
func (w *Win32) ReadPNG(maxBytes int) ([]byte, error) {
	var out []byte
	err := w.do(func() error {
		if err := w.open(); err != nil {
			return err
		}
		defer closeClipboard()
		if w.secretNow() {
			return ErrNone
		}
		var err error
		out, err = readGlobal(w.fmtPNG, maxBytes)
		return err
	})
	return out, err
}

// ReadFiles reads CF_HDROP (at most maxFiles paths).
func (w *Win32) ReadFiles(maxFiles int) ([]string, error) {
	var out []string
	err := w.do(func() error {
		if err := w.open(); err != nil {
			return err
		}
		defer closeClipboard()
		b, err := readGlobal(cfHDROP, dropFilesHeader+maxFiles*(MaxPath+1)*2+2)
		if err != nil {
			return err
		}
		out, err = DecodeHDROP(b, maxFiles)
		return err
	})
	return out, err
}

// write replaces the clipboard with one format plus the markers: FormatOwn ("1"), FormatExclude (clipboard monitors
// ignore it), FormatHistory and FormatCloud as DWORD 0 (kept out of the clipboard history and the cloud clipboard).
// shared records that the content came from clipboard sharing (ClearIfOwned(false) leaves it).
func (w *Win32) write(f uintptr, data []byte, shared bool) error {
	return w.do(func() error {
		if err := w.open(); err != nil {
			return err
		}
		if r, _, err := procEmptyClipboard.Call(); r == 0 {
			closeClipboard()
			return fmt.Errorf("EmptyClipboard: %w", err)
		}
		zero := []byte{0, 0, 0, 0}
		for _, m := range []struct {
			f uintptr
			d []byte
		}{{f, data}, {w.fmtOwn, []byte("1")}, {w.fmtExclude, zero}, {w.fmtHistory, zero}, {w.fmtCloud, zero}} {
			if err := setGlobal(m.f, m.d); err != nil {
				closeClipboard()
				return err
			}
		}
		// The sequence number is read after closing, when the change is complete (verify in the VM that a write
		// changes it exactly once)
		closeClipboard()
		w.mu.Lock()
		w.lastSeq = sequence()
		w.lastShared = shared
		w.mu.Unlock()
		return nil
	})
}

// WriteText puts committed text on the clipboard (CF_UNICODETEXT; the clipboard text method). The encoded copy is
// cleared after use.
func (w *Win32) WriteText(s string) error {
	b := EncodeText(s)
	defer clear(b)
	return w.write(cfUnicodeText, b, false)
}

// WriteSharedText puts text from clipboard sharing on the clipboard (CF_UNICODETEXT).
func (w *Win32) WriteSharedText(s string) error {
	b := EncodeText(s)
	defer clear(b)
	return w.write(cfUnicodeText, b, true)
}

// WriteSharedPNG puts a PNG image from clipboard sharing on the clipboard (the registered "PNG" format; D15).
func (w *Win32) WriteSharedPNG(png []byte) error { return w.write(w.fmtPNG, png, true) }

// WriteFiles puts a file list on the clipboard (CF_HDROP; for clipboard sharing of files, not used yet).
func (w *Win32) WriteFiles(paths []string) error {
	b, err := EncodeHDROP(paths)
	if err != nil {
		return err
	}
	return w.write(cfHDROP, b, true)
}

// OwnsCurrent reports whether the current content is still the one we wrote last (no other copy since; D12).
func (w *Win32) OwnsCurrent() bool {
	w.mu.Lock()
	last := w.lastSeq
	w.mu.Unlock()
	return last != 0 && sequence() == last
}

// ClearIfOwned empties the clipboard only if the current content is ours (D12: content copied on the host since is
// left alone). With all false, only committed text is cleared (content from clipboard sharing stays, as on Linux). It
// reports whether it cleared.
func (w *Win32) ClearIfOwned(all bool) (bool, error) {
	cleared := false
	err := w.do(func() error {
		w.mu.Lock()
		shared := w.lastShared
		w.mu.Unlock()
		if !w.OwnsCurrent() || (shared && !all) {
			return nil
		}
		if err := w.open(); err != nil {
			return err
		}
		defer closeClipboard()
		// re-check with the clipboard open (nobody can write now); the marker guards against a write by another
		// program right after ours, before our sequence number was read
		if !w.OwnsCurrent() || !available(w.fmtOwn) {
			return nil
		}
		if r, _, err := procEmptyClipboard.Call(); r == 0 {
			return fmt.Errorf("EmptyClipboard: %w", err)
		}
		cleared = true
		w.mu.Lock()
		w.lastSeq = 0
		w.mu.Unlock()
		return nil
	})
	return cleared, err
}
