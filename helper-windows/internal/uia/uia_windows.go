package uia

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	ole32            = windows.NewLazySystemDLL("ole32.dll")
	procCreate       = ole32.NewProc("CoCreateInstance")
	clsidAutomation8 = windows.GUID{Data1: 0xe22ad333, Data2: 0xb25f, Data3: 0x460c, Data4: [8]byte{0x83, 0xd0, 0x05, 0x81, 0x10, 0x73, 0x95, 0xc9}}
	iidAutomation2   = windows.GUID{Data1: 0x34723aff, Data2: 0x0c9d, Data3: 0x49d0, Data4: [8]byte{0x98, 0x96, 0x7a, 0xb5, 0x2d, 0xf8, 0xcd, 0x8a}}
)

// Positions in the method tables (UIAutomationClient.h, in the order of the declarations).
const (
	methodRelease             = 2
	automationFocusedElement  = 8  // IUIAutomation::GetFocusedElement
	automationSetConnTimeout  = 61 // IUIAutomation2::put_ConnectionTimeout
	automationSetTransTimeout = 63 // IUIAutomation2::put_TransactionTimeout
	elementIsPassword         = 35 // IUIAutomationElement::get_CurrentIsPassword
)

// queryTimeoutMs bounds one query to a program that does not respond.
const queryTimeoutMs = 1000

// object is a COM interface pointer.
type object struct{ vtbl *[64]uintptr }

// call calls method n and returns its HRESULT as an error. The directive keeps the variables whose addresses are in args
// in place until it returns: this is not a call of package syscall itself, for which the compiler does so.
//
//go:uintptrescapes
func (o *object) call(n int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vtbl[n], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	if int32(r) < 0 {
		return syscall.Errno(uint32(r))
	}
	return nil
}

func (o *object) release() { _ = o.call(methodRelease) }

// Start returns a Watcher that answers until ctx ends, or an error if UI Automation is not available.
func Start(ctx context.Context) (*Watcher, error) {
	ready := make(chan error, 1)
	var automation *object
	w := newWatcher(func() (bool, error) { return passwordFocused(automation) })
	go func() {
		// COM is set up per thread
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := windows.CoInitializeEx(0, windows.COINIT_MULTITHREADED); err != nil {
			ready <- fmt.Errorf("CoInitializeEx: %w", err)
			return
		}
		defer windows.CoUninitialize()
		const inprocServer = 1
		r, _, _ := procCreate.Call(uintptr(unsafe.Pointer(&clsidAutomation8)), 0, inprocServer,
			uintptr(unsafe.Pointer(&iidAutomation2)), uintptr(unsafe.Pointer(&automation)))
		if int32(r) < 0 || automation == nil {
			ready <- fmt.Errorf("cannot create the UI Automation client: %w", syscall.Errno(uint32(r)))
			return
		}
		defer automation.release()
		if err := errors.Join(automation.call(automationSetConnTimeout, queryTimeoutMs),
			automation.call(automationSetTransTimeout, queryTimeoutMs)); err != nil {
			ready <- fmt.Errorf("cannot set the UI Automation timeouts: %w", err)
			return
		}
		ready <- nil
		w.run(ctx)
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	return w, nil
}

func passwordFocused(automation *object) (bool, error) {
	var element *object
	if err := automation.call(automationFocusedElement, uintptr(unsafe.Pointer(&element))); err != nil {
		return false, err
	}
	if element == nil { // nothing has the focus
		return false, nil
	}
	defer element.release()
	var is int32
	if err := element.call(elementIsPassword, uintptr(unsafe.Pointer(&is))); err != nil {
		return false, err
	}
	return is != 0, nil
}
