// Package backend defines the common types of "backends" that capture the screen and inject input.
//
// In phase 2a the only implementation uses the Mutter API directly (backend/mutter).
// It is kept so that a portal (xdg-desktop-portal) backend can be added behind the same interface if GNOME restricts
// the Mutter API in the future (docs/ARCHITECTURE.md).
package backend

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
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
	// Resizable means that the virtual monitor takes the size that the reader of the stream asks for (Resizer)
	Resizable bool
	// CursorMetadata means the stream does not draw the cursor into the video but delivers it as PipeWire buffer
	// metadata (Mutter's cursor-mode=metadata). It is then read with y2-capture (pipewiresrc drops the cursor shape)
	CursorMetadata bool
}

// Resizer is a Session with a Stream that can be Resizable. SetSize only notes the size, for Stream and for MotionAbs:
// the monitor changes when the reader of the stream asks for it (video.Encoder.Resize).
type Resizer interface{ SetSize(w, h int) }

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
	// ClipboardEnabled reports whether the session's clipboard could be enabled.
	ClipboardEnabled() bool
	// SetClipboard makes this session the clipboard owner with the content (the marker type MarkerMIME is added).
	// The returned channel is closed once this content has been handed to some application at least once.
	SetClipboard(c ClipContent) (served <-chan struct{}, err error)
	// OwnedClipboard returns the content this session wrote, if it is still the clipboard owner.
	OwnedClipboard() (ClipContent, bool)
	// ReadClipboard reads the current content of type mime from another clipboard owner. More than limit bytes is
	// ErrTooLarge. It gives up when ctx ends.
	ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error)
	// WatchClipboard sets fn to be called (from another goroutine, in order) whenever the clipboard owner changes:
	// own is true when this session became the owner; otherwise mimes are the types the new owner offers.
	WatchClipboard(fn func(own bool, mimes []string))
	// ClearClipboard overwrites the clipboard with empty content if this session wrote the current content and is
	// still the owner (D12), and waits up to wait for it to be handed out (GNOME keeps the last content even after the
	// clipboard owner goes away, so leaving it would keep it after a disconnect). With all false, only committed text
	// is cleared (content from clipboard sharing is left). Returns true if it overwrote the content.
	ClearClipboard(wait time.Duration, all bool) (cleared bool, err error)
	// Done is closed when the session is closed from outside (the stop button in the top bar, a change of the monitor
	// configuration, etc.).
	Done() <-chan struct{}
	// Close stops the session. It may be called any number of times.
	Close() error
}

// MarkerMIME is offered with everything y2-remote puts on the clipboard, so that whether the current content came from
// y2-remote can be seen without reading it (docs/CLIPBOARD.md section 6).
const MarkerMIME = "application/x-y2-remote"

// TextMIMEs are the MIME types offered for text. X11 types are included for Xwayland applications.
var TextMIMEs = []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "TEXT", "STRING"}

// ErrTooLarge means clipboard content was larger than the limit (the same error as clipshare.ErrTooLarge, so that
// clipboard sharing recognizes it).
var ErrTooLarge = clipshare.ErrTooLarge

// ErrClosedOutside means that the session was closed from outside (Done) while it was being opened.
var ErrClosedOutside = errors.New("session was closed right after starting")

// ClipContent is content y2-remote puts on the clipboard.
type ClipContent struct {
	// Types maps MIME types to their content (the same bytes may be shared by several types).
	Types map[string][]byte
	// Shared means it came from clipboard sharing (not committed text). Committed text pasted through the clipboard
	// puts shared content back afterwards.
	Shared bool
}

// TextContent returns text offered under TextMIMEs.
func TextContent(text string, shared bool) ClipContent {
	b := []byte(text)
	m := make(map[string][]byte, len(TextMIMEs))
	for _, t := range TextMIMEs {
		m[t] = b
	}
	return ClipContent{Types: m, Shared: shared}
}

// Empty reports whether every type except the markers is empty.
func (c ClipContent) Empty() bool {
	for t, b := range c.Types {
		if len(b) > 0 && t != MarkerMIME && t != clipshare.MIMESecret {
			return false
		}
	}
	return true
}

// Opener creates sessions.
type Opener interface {
	Name() string
	Open(ctx context.Context) (Session, error)
}
