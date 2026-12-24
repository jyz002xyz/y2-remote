// Package inject converts IPC input (MOTION, BUTTON, WHEEL, KEY, TEXT, release_all) into backend operations.
// It tracks the keys and buttons it injected and has not released yet, and releases them all on release_all and on
// IPC disconnect (docs/IPC.md chapter 6).
package inject

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
)

// Mouse buttons (BTN_* in linux/input-event-codes.h), in the bit order of IPC buttons (W3C PointerEvent.buttons).
var buttonCodes = [5]int32{
	0x110, // bit0 left (BTN_LEFT)
	0x111, // bit1 right (BTN_RIGHT)
	0x112, // bit2 middle (BTN_MIDDLE)
	0x113, // bit3 back (BTN_SIDE)
	0x114, // bit4 forward (BTN_EXTRA)
}

var buttonNames = [5]string{"left", "right", "middle", "back", "forward"}

// wheelNotch is one notch of the IPC wheel. smoothPerNotch is one notch in Mutter's NotifyPointerAxis.
const (
	wheelNotch     = 120
	smoothPerNotch = 10.0
)

// ServeWait is the maximum time to wait, after pasting committed text, for the paste target to receive the clipboard
// content. It waits so that following keys (Enter, etc.) are not processed before the paste, and so that the next
// TEXT does not overwrite the clipboard content.
var ServeWait = 500 * time.Millisecond

// PasteKeys converts paste keys written like "ctrl+v" into a list of evdev key codes.
func PasteKeys(spec string) ([]uint32, error) {
	alias := map[string]string{
		"ctrl": "ControlLeft", "control": "ControlLeft", "shift": "ShiftLeft",
		"alt": "AltLeft", "super": "MetaLeft", "meta": "MetaLeft", "insert": "Insert",
	}
	var out []uint32
	for _, p := range strings.Split(strings.ToLower(spec), "+") {
		code, ok := alias[p]
		if !ok && len(p) == 1 && p[0] >= 'a' && p[0] <= 'z' {
			code, ok = "Key"+strings.ToUpper(p), true
		}
		if !ok {
			return nil, fmt.Errorf("cannot parse paste keys %q (e.g. ctrl+v, ctrl+shift+v, shift+insert)", spec)
		}
		k, _ := keymap.Evdev(code)
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil, errors.New("paste keys are empty")
	}
	return out, nil
}

// ToStream converts normalized coordinates (0-1) to coordinates in the range w x h (PointerWidth and PointerHeight
// of backend.Stream). Values out of range are clamped to the edges (w-1 and h-1 at the right and bottom).
func ToStream(x, y float32, w, h float64) (float64, float64) {
	clamp := func(v float32, size float64) float64 {
		f := float64(v) * size
		if math.IsNaN(f) || f < 0 {
			return 0
		}
		return math.Min(f, size-1)
	}
	return clamp(x, w), clamp(y, h)
}

// Injector handles injection into one session. Methods are called in order from the IPC receive goroutine.
type Injector struct {
	s     backend.Session
	log   *slog.Logger
	paste []uint32
	// If commit is non-nil, committed text is entered with it (the IBus engine; the clipboard is not used).
	// If nil, the fallback method (clipboard and paste keys) is used
	commit TextCommitter

	mu      sync.Mutex
	keys    map[uint32]string // pressed keys (evdev -> code)
	buttons uint8             // pressed buttons (IPC bits)

	pasteMu    sync.Mutex  // held while pasting or clearing
	pasteClear *time.Timer // clears the clipboard after the last paste
}

// TextCommitter is a way to enter committed text (the IBus engine, ibus.Committer).
type TextCommitter interface {
	CommitText(text string) error
}

// CommitSettle is the time to wait after delivering committed text, so that following keys (Enter, etc.) do not
// reach the application before the committed text (committed text goes through IBus and keys through Mutter, which
// are different paths).
var CommitSettle = 30 * time.Millisecond

// New creates an Injector. paste is the keys used to paste committed text in the fallback method (clipboard) (the
// result of PasteKeys).
func New(s backend.Session, log *slog.Logger, paste []uint32) *Injector {
	return &Injector{s: s, log: log, paste: paste, keys: map[uint32]string{}}
}

// SetTextCommitter makes committed text be entered with c (IBus). nil switches back to the fallback method
// (clipboard).
func (in *Injector) SetTextCommitter(c TextCommitter) {
	in.mu.Lock()
	in.commit = c
	in.mu.Unlock()
}

// ClipboardClearWait is how long to wait for the empty content to be read after clearing the clipboard.
var ClipboardClearWait = 500 * time.Millisecond

// ClearClipboard overwrites the clipboard with empty content if y2-remote wrote the current content and is still the
// owner (because GNOME keeps the last content even after the owner goes away). all=true (when screen sharing stops,
// D12) also clears content from clipboard sharing; all=false (when switching back to the IBus method) clears only
// committed text. Returns true if it overwrote the content.
func (in *Injector) ClearClipboard(all bool) (bool, error) {
	in.pasteMu.Lock()
	defer in.pasteMu.Unlock()
	if in.pasteClear != nil {
		in.pasteClear.Stop()
	}
	return in.s.ClearClipboard(ClipboardClearWait, all)
}

func (in *Injector) move(x, y float32) error {
	st := in.s.Stream()
	sx, sy := ToStream(x, y, st.PointerWidth, st.PointerHeight)
	return in.s.MotionAbs(sx, sy)
}

// Motion moves the pointer.
func (in *Injector) Motion(x, y float32) error { return in.move(x, y) }

// Button moves to (x, y) and then presses or releases buttons according to the difference from the previous state.
func (in *Injector) Button(x, y float32, buttons uint8) error {
	if err := in.move(x, y); err != nil {
		return err
	}
	in.mu.Lock()
	prev := in.buttons
	in.mu.Unlock()
	var errs []error
	for i, code := range buttonCodes {
		bit := uint8(1) << i
		if prev&bit == buttons&bit {
			continue
		}
		down := buttons&bit != 0
		if err := in.s.Button(code, down); err != nil {
			errs = append(errs, err)
			continue
		}
		in.mu.Lock()
		if down {
			in.buttons |= bit
		} else {
			in.buttons &^= bit
		}
		in.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Wheel moves to (x, y) and then turns the wheel. Multiples of 120 are sent as notches, other values as continuous
// amounts.
func (in *Injector) Wheel(x, y float32, dx, dy int16) error {
	if err := in.move(x, y); err != nil {
		return err
	}
	var sdx, sdy float64
	var errs []error
	for _, a := range []struct {
		v    int16
		axis backend.Axis
		s    *float64
	}{{dy, backend.AxisVertical, &sdy}, {dx, backend.AxisHorizontal, &sdx}} {
		switch {
		case a.v == 0:
		case a.v%wheelNotch == 0:
			errs = append(errs, in.s.AxisDiscrete(a.axis, int32(a.v/wheelNotch)))
		default:
			*a.s = float64(a.v) * smoothPerNotch / wheelNotch
		}
	}
	if sdx != 0 || sdy != 0 {
		errs = append(errs, in.s.AxisSmooth(sdx, sdy))
	}
	return errors.Join(errs...)
}

// Key presses or releases the key code. Codes missing from the table are ignored (logged only).
// Repeated presses of a key that is already down (client key repeat) are dropped, because the compositor does its own
// repeat. Releases of keys that are not down are dropped too.
func (in *Injector) Key(code string, down bool) error { return in.key(code, down, true) }

// KeyQuiet is Key without any log line (used in secure input scenes, where nothing about input is logged).
func (in *Injector) KeyQuiet(code string, down bool) error { return in.key(code, down, false) }

func (in *Injector) key(code string, down, logging bool) error {
	k, ok := keymap.Evdev(code)
	if !ok {
		if logging {
			in.log.Warn("key not in the conversion table; ignoring it", "code", keymap.LogName(code))
		}
		return nil
	}
	in.mu.Lock()
	_, held := in.keys[k]
	in.mu.Unlock()
	if down == held {
		if logging {
			in.log.Debug("dropped a key whose pressed state does not change", "code", keymap.LogName(code), "down", down)
		}
		return nil
	}
	if err := in.s.Key(k, down); err != nil {
		return err
	}
	in.mu.Lock()
	if down {
		in.keys[k] = code
	} else {
		delete(in.keys, k)
	}
	in.mu.Unlock()
	return nil
}

// Text enters committed text. If there is an IBus engine it is delivered through it (the clipboard is not used);
// otherwise the fallback method (pasting through the clipboard) is used.
func (in *Injector) Text(text string) error {
	in.mu.Lock()
	c := in.commit
	in.mu.Unlock()
	if c != nil {
		if err := c.CommitText(text); err != nil {
			return fmt.Errorf("cannot deliver committed text through IBus: %w", err)
		}
		time.Sleep(CommitSettle)
		return nil
	}
	return in.pasteText(text)
}

// pasteText enters committed text by pasting through the clipboard. The previous clipboard content is overwritten,
// except that content clipboard sharing put there (y2-remote still being the owner) is put back after the paste
// (docs/CLIPBOARD.md section 6). Content of other applications is not read.
// Paste keys the user is already holding down (for example while holding Ctrl) are not pressed or released.
//
// The text does not stay in the clipboard: PastedTextKept after the last one it is overwritten with empty content. (Not
// right after the paste, because the first reader can be GNOME's clipboard persistence and not the application.)
func (in *Injector) pasteText(text string) error {
	in.pasteMu.Lock()
	defer in.pasteMu.Unlock()
	if in.pasteClear != nil {
		in.pasteClear.Stop()
	}
	defer func() {
		in.pasteClear = time.AfterFunc(PastedTextKept, in.clearPasted)
	}()
	prev, owned := in.s.OwnedClipboard()
	restore := owned && prev.Shared
	served, err := in.s.SetClipboard(backend.TextContent(text, false))
	if err != nil {
		return err
	}
	if restore {
		defer func() {
			if _, err := in.s.SetClipboard(prev); err != nil {
				in.log.Warn("cannot put the shared clipboard content back after pasting committed text", "err", err)
			}
		}()
	}
	in.mu.Lock()
	var press []uint32
	for _, k := range in.paste {
		if _, held := in.keys[k]; !held {
			press = append(press, k)
		}
	}
	in.mu.Unlock()
	var errs []error
	for _, k := range press {
		errs = append(errs, in.s.Key(k, true))
	}
	for _, k := range slices.Backward(press) {
		errs = append(errs, in.s.Key(k, false))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	select {
	case <-served:
	case <-time.After(ServeWait):
		in.log.Warn("paste target did not receive the clipboard content (it may not support pasting)", "wait", ServeWait)
	}
	return nil
}

// PastedTextKept is how long committed text entered with the fallback method stays in the clipboard.
var PastedTextKept = 3 * time.Second

func (in *Injector) clearPasted() {
	in.pasteMu.Lock()
	defer in.pasteMu.Unlock()
	if _, err := in.s.ClearClipboard(ClipboardClearWait, false); err != nil {
		in.log.Debug("cannot clear the committed text from the clipboard", "err", err)
	}
}

// ReleaseAll releases all pressed keys and buttons and returns what was released (e.g. "keys=[ShiftLeft]
// buttons=[left]"). Keys that enter characters appear once, as MaskedKey, however many there were.
func (in *Injector) ReleaseAll() string {
	in.mu.Lock()
	keys := make([]uint32, 0, len(in.keys))
	names := make([]string, 0, len(in.keys))
	for k, c := range in.keys {
		keys = append(keys, k)
		names = append(names, keymap.LogName(c))
	}
	buttons := in.buttons
	in.mu.Unlock()
	slices.Sort(keys)
	slices.Sort(names)
	names = slices.Compact(names)
	var failed error
	for _, k := range keys {
		if err := in.s.Key(k, false); err != nil {
			failed = err
		}
	}
	if failed != nil {
		in.log.Warn("key release failed", "err", failed) // not which keys: they can be characters
	}
	var bnames []string
	for i, code := range buttonCodes {
		if buttons&(1<<i) != 0 {
			bnames = append(bnames, buttonNames[i])
			if err := in.s.Button(code, false); err != nil {
				in.log.Warn("button release failed", "button", buttonNames[i], "err", err)
			}
		}
	}
	in.mu.Lock()
	clear(in.keys)
	in.buttons = 0
	in.mu.Unlock()
	return fmt.Sprintf("keys=[%s] buttons=[%s]", strings.Join(names, ","), strings.Join(bnames, ","))
}
