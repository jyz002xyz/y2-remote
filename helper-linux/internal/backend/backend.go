// Package backend defines the common types of "backends" that capture the screen and inject input.
//
// In phase 2a the only implementation uses the Mutter API directly (backend/mutter).
// It is kept so that a portal (xdg-desktop-portal) backend can be added behind the same interface if GNOME restricts
// the Mutter API in the future (docs/ARCHITECTURE.md).
package backend

import (
	"context"
	"os"
	"time"
)

// Stream is the screen being captured (a PipeWire node).
type Stream struct {
	Node   uint32 // PipeWire node ID
	Width  int    // video width (size in Mutter's Stream.Parameters; used as the encoder input size)
	Height int    // likewise, the height
	// PointerWidth and PointerHeight are the coordinate range of MotionAbs (the values corresponding to the normalized
	// coordinate 1.0). In Mutter this is the size of the monitor's current mode (physical pixels, swapped if rotated).
	// It may differ from the video size (measured 2026-12-14: on a 2560x1600 panel at scale 1.667, the video is
	// 1536x960 and the range is 2560x1600)
	PointerWidth, PointerHeight float64
	Remote                      *os.File // PipeWire connection (fd from the portal's OpenPipeWireRemote); nil means the default connection
	Name                        string   // for display (monitor connector name, etc.)
	Virtual                     bool     // a virtual monitor (RecordVirtual) is being captured
	// CursorMetadata means the stream does not draw the cursor into the video but delivers it as PipeWire buffer
	// metadata (Mutter's cursor-mode=metadata). It is then read with y2-capture (pipewiresrc drops the cursor shape)
	CursorMetadata bool
}

// Axis is a wheel axis.
type Axis uint32

const (
	AxisVertical   Axis = 0
	AxisHorizontal Axis = 1
)

// Session is one screen capture and input injection session. Methods may be called concurrently.
type Session interface {
	// Stream returns the screen being captured.
	Stream() Stream
	// MotionAbs moves the pointer to (x, y) in the stream's coordinate system.
	MotionAbs(x, y float64) error
	// Button presses or releases a mouse button (evdev BTN_*).
	Button(button int32, down bool) error
	// AxisDiscrete turns the wheel in notches (positive is down/right).
	AxisDiscrete(axis Axis, steps int32) error
	// AxisSmooth turns the wheel by a continuous amount. 1 notch = 10 (Mutter's unit).
	AxisSmooth(dx, dy float64) error
	// Key presses or releases a key (evdev KEY_*).
	Key(keycode uint32, down bool) error
	// SetClipboardText sets the clipboard content to text (the caller pastes with keys).
	// The returned channel is closed once this content has been handed to some application at least once.
	SetClipboardText(text string) (served <-chan struct{}, err error)
	// ClearClipboard overwrites the clipboard with empty content if the content this session wrote is still in use
	// (this session is still the owner), and waits up to wait for it to be handed out (GNOME keeps the last content
	// even after the clipboard owner goes away, so leaving it would keep it after a disconnect). Returns true if it
	// overwrote the content.
	ClearClipboard(wait time.Duration) (cleared bool, err error)
	// Done is closed when the session is closed from outside (the stop button in the top bar, a change of the monitor
	// configuration, etc.).
	Done() <-chan struct{}
	// Close stops the session. It may be called any number of times.
	Close() error
}

// Opener creates sessions.
type Opener interface {
	Name() string
	Open(ctx context.Context) (Session, error)
}
