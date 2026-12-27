//go:build !linux

package shell

import "context"

// Terminals are opened only on Linux so far; the gateway and shell-service refuse to start with shell = true elsewhere.

// Host is the Starter of this system.
type Host struct{}

// NewHost returns a Starter that opens nothing.
func NewHost(string) *Host { return &Host{} }

// Start implements Starter.
func (*Host) Start(Size) (Terminal, bool, error) { return nil, false, errUnsupported }

// Keeps implements Starter.
func (*Host) Keeps() bool { return false }

// Desktop looks at the owner's desktop.
type Desktop struct{ Closed func() }

// NewDesktop returns a Desktop that knows nothing.
func NewDesktop(func(open int) (summary, body, button string)) *Desktop { return &Desktop{} }

// Lock implements Config.Lock.
func (*Desktop) Lock(context.Context) LockState { return LockUnknown }

// Show implements Config.Notify.
func (*Desktop) Show(int) {}
