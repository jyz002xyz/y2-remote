package input

import (
	"errors"
	"unicode/utf16"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/scancode"
)

// keyEvent is a key press or release by scan code.
func keyEvent(k scancode.Key, down bool) Event {
	f := uint32(KeyScanCode)
	if k.Extended {
		f |= KeyExtended
	}
	if !down {
		f |= KeyUp
	}
	return Event{Scan: k.Code, Flags: f}
}

var (
	keyEnter     = mustKey("Enter")
	keyTab       = mustKey("Tab")
	keyShiftLeft = mustKey("ShiftLeft")
	keyCtrlLeft  = mustKey("ControlLeft")
	keyV         = mustKey("KeyV")
)

func mustKey(code string) scancode.Key {
	k, ok := scancode.Lookup(code)
	if !ok {
		panic("input: no scan code for " + code)
	}
	return k
}

// UnicodeEvents builds the events that type text with KEYEVENTF_UNICODE (the `keyevent` text method): each UTF-16 code
// unit is pressed and released, so a character outside the BMP becomes a surrogate pair of two press/release events.
// Newline and tab are sent as the Enter and Tab keys (applications do not treat a Unicode LF or TAB as those keys);
// other control characters are dropped.
func UnicodeEvents(text string) []Event {
	out := make([]Event, 0, 2*len(text))
	for _, r := range text {
		switch {
		case r == '\n':
			out = append(out, keyEvent(keyEnter, true), keyEvent(keyEnter, false))
			continue
		case r == '\t':
			out = append(out, keyEvent(keyTab, true), keyEvent(keyTab, false))
			continue
		case r < 0x20 || (r >= 0x7f && r < 0xa0):
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			out = append(out, Event{Scan: u, Flags: KeyUnicode}, Event{Scan: u, Flags: KeyUnicode | KeyUp})
		}
	}
	return out
}

// KeyLookup returns the physical key (W3C KeyboardEvent.code) and whether Shift is needed to type r on the host's
// keyboard layout, or ok=false if r cannot be typed (ipc/keychars for the host layout).
type KeyLookup func(r rune) (code string, shift bool, ok bool)

// ErrUntypeable means the text has a character that cannot be typed on the host's layout. Nothing was typed. The error
// carries no information about the text.
var ErrUntypeable = errors.New("text has characters that cannot be typed on the host keyboard layout")

// errTyping is returned when injecting keystrokes failed (without details that could reveal what was typed).
var errTyping = errors.New("cannot inject keystrokes")

// SecureEvents converts text into scan-code keystrokes on the host's layout (secure input scenes: the secure desktop
// and password fields; docs/SECURE-INPUT.md). Newline and tab become Enter and Tab.
//
// capsLock is the host's Caps Lock state: it inverts Shift for letters. heldShift are Shift keys the user is holding
// (pressed through KEY and not released): they are released around characters that must not be shifted and pressed
// again afterwards; when Shift is needed and none is held, ShiftLeft is pressed around the character.
// If any character cannot be typed it returns ErrUntypeable and no events.
func SecureEvents(text string, lookup KeyLookup, capsLock bool, heldShift []scancode.Key) ([]Event, error) {
	out := make([]Event, 0, 4*len(text))
	fail := func() ([]Event, error) {
		clear(out)
		return nil, ErrUntypeable
	}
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
		if !ok {
			return fail()
		}
		k, ok := scancode.Lookup(code)
		if !ok {
			return fail()
		}
		if capsLock && isLetter(r) {
			shift = !shift
		}
		switch {
		case shift && len(heldShift) == 0:
			out = append(out, keyEvent(keyShiftLeft, true), keyEvent(k, true), keyEvent(k, false), keyEvent(keyShiftLeft, false))
		case !shift && len(heldShift) > 0:
			for _, s := range heldShift {
				out = append(out, keyEvent(s, false))
			}
			out = append(out, keyEvent(k, true), keyEvent(k, false))
			for _, s := range heldShift {
				out = append(out, keyEvent(s, true))
			}
		default:
			out = append(out, keyEvent(k, true), keyEvent(k, false))
		}
	}
	return out, nil
}

func isLetter(r rune) bool { return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') }

// pasteEvents presses Ctrl+V (the `clipboard` text method), leaving out Ctrl if the user already holds a Control key.
func pasteEvents(ctrlHeld bool) []Event {
	if ctrlHeld {
		return []Event{keyEvent(keyV, true), keyEvent(keyV, false)}
	}
	return []Event{keyEvent(keyCtrlLeft, true), keyEvent(keyV, true), keyEvent(keyV, false), keyEvent(keyCtrlLeft, false)}
}
