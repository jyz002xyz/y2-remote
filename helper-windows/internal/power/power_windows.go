//go:build windows

// Package power keeps the display on while the screen is shared and turns it on at the start of sharing
// (docs/HELPER-WINDOWS.md, "Display off"). While the display is off, Windows draws nothing new, so y2-wincap gets no
// frame and the client sees no picture; and once it is off, nothing the client sends reaches a screen it can see.
package power

import (
	"context"
	"runtime"

	"golang.org/x/sys/windows"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
)

var (
	kernel32                    = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecutionState = kernel32.NewProc("SetThreadExecutionState")
)

const (
	esSystemRequired  = 0x00000001
	esDisplayRequired = 0x00000002
	esContinuous      = 0x80000000
)

// KeepAwake keeps the display on and the computer awake until ctx ends. The request belongs to the calling thread,
// so it runs on a locked OS thread and is withdrawn on that same thread at the end. The lock screen still comes when
// Windows locks the session for other reasons (Win+L, the policy for inactivity); only the display and sleep timers
// are held off.
func KeepAwake(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procSetThreadExecutionState.Call(esContinuous | esDisplayRequired | esSystemRequired)
	<-ctx.Done()
	procSetThreadExecutionState.Call(esContinuous)
}

// WakeDisplay turns the display on if it is off: a mouse move by zero (no pointer movement, no click, nothing an
// application acts on) counts as user input and resets the display timer. An error means the move was not inserted
// (for example, the input desktop is the lock screen, which the user helper cannot reach).
func WakeDisplay() error {
	procSetThreadExecutionState.Call(esDisplayRequired)
	return input.SystemSender{}.Send([]input.Event{{Mouse: true, Flags: input.MouseMove}})
}
