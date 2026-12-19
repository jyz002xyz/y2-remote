package inject

import (
	"errors"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
)

// KeyLookup returns the physical key (W3C KeyboardEvent.code) and whether Shift is needed to type r on the host's
// keyboard layout, or ok=false if r cannot be typed (ipc/keychars for the host layout).
type KeyLookup func(r rune) (code string, shift bool, ok bool)

// ErrUntypeable means the text has a character that cannot be typed on the host's layout. Nothing was typed. The
// error carries no information about the text.
var ErrUntypeable = errors.New("text has characters that cannot be typed on the host keyboard layout")

// errTyping is returned when injecting a keystroke failed (without details that could reveal what was typed).
var errTyping = errors.New("cannot inject keystrokes")

// stroke is one character as a key press.
type stroke struct {
	key   uint32
	shift bool
}

// planKeystrokes converts text into keystrokes with lookup. Newline and tab become Enter and Tab. If any character
// cannot be typed it returns ErrUntypeable and no keystrokes.
func planKeystrokes(text string, lookup KeyLookup) ([]stroke, error) {
	out := make([]stroke, 0, len(text))
	for _, r := range text {
		var code string
		var shift, ok bool
		switch r {
		case '\n':
			code, ok = "Enter", true
		case '\t':
			code, ok = "Tab", true
		default:
			code, shift, ok = lookup(r)
		}
		var k uint32
		if ok {
			k, ok = keymap.Evdev(code)
		}
		if !ok {
			clear(out)
			return nil, ErrUntypeable
		}
		out = append(out, stroke{key: k, shift: shift})
	}
	return out, nil
}

// TypeText types text as keystrokes on the host's layout (secure input scenes: the lock screen and password fields,
// docs/SECURE-INPUT.md). Shift is pressed around characters that need it; Shift keys the user is holding are released
// around characters that must not be shifted and pressed again afterwards. If any character cannot be typed, nothing
// is typed and ErrUntypeable is returned. Nothing is logged, and errors carry no information about the text.
func (in *Injector) TypeText(text string, lookup KeyLookup) error {
	plan, err := planKeystrokes(text, lookup)
	if err != nil {
		return err
	}
	defer clear(plan)
	shiftL, _ := keymap.Evdev("ShiftLeft")
	in.mu.Lock()
	var heldShift []uint32
	for k := range in.keys {
		if c := in.keys[k]; c == "ShiftLeft" || c == "ShiftRight" {
			heldShift = append(heldShift, k)
		}
	}
	in.mu.Unlock()
	var errs []error
	key := func(k uint32, down bool) {
		if err := in.s.Key(k, down); err != nil {
			errs = append(errs, err)
		}
	}
	for _, st := range plan {
		switch {
		case st.shift && len(heldShift) == 0:
			key(shiftL, true)
			key(st.key, true)
			key(st.key, false)
			key(shiftL, false)
		case !st.shift && len(heldShift) > 0:
			for _, k := range heldShift {
				key(k, false)
			}
			key(st.key, true)
			key(st.key, false)
			for _, k := range heldShift {
				key(k, true)
			}
		default:
			key(st.key, true)
			key(st.key, false)
		}
		if len(errs) > 0 {
			return errTyping
		}
	}
	return nil
}
