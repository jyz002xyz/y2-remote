package input

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/scancode"
)

// Sender delivers events to the system (SendInput; a fake in tests).
type Sender interface {
	// Send injects the events as one SendInput call (so no other input is interleaved). It returns an error if not all
	// of them were inserted
	Send(events []Event) error
	// Screens returns the primary monitor and the virtual desktop (virtual-desktop pixels)
	Screens() (primary, virtual Rect, err error)
	// CapsLock reports the host's Caps Lock state
	CapsLock() bool
}

// ErrNotNow is wrapped by a Sender's error when the desktop or window in front changed and may not get this input any
// more (an expected race, not a failure).
var ErrNotNow = errors.New("the window or desktop in front changed")

// Injector handles injection for one screen sharing period. Methods are called in order from the IPC receive
// goroutine (SetMonitor from the metadata reader).
type Injector struct {
	s   Sender
	log *slog.Logger

	mu      sync.Mutex
	keys    map[string]scancode.Key // pressed keys (KeyboardEvent.code -> scan code)
	buttons uint8                   // pressed buttons (IPC bits)
	mon     Rect                    // captured monitor (y2-wincap MONITOR); the primary monitor until it is known

	releaseUnheld bool // key releases are injected even for keys this Injector did not press (SetReleaseUnheld)

	sleep func(time.Duration) // time.Sleep (replaced in tests)
}

// SetReleaseUnheld makes Key inject releases of keys this Injector did not press (the secure helper, decision D25).
// When an elevated window comes to the front, the user helper's releases are dropped by UIPI, so keys it pressed would
// stay down; the gateway then sends their releases here, through the helper that is not subject to UIPI.
func (in *Injector) SetReleaseUnheld(on bool) {
	in.mu.Lock()
	in.releaseUnheld = on
	in.mu.Unlock()
}

// New creates an Injector.
func New(s Sender, log *slog.Logger) *Injector {
	return &Injector{s: s, log: log, keys: map[string]scancode.Key{}, sleep: time.Sleep}
}

// SetMonitor sets the captured monitor (virtual-desktop pixels) that normalized pointer coordinates refer to.
func (in *Injector) SetMonitor(r Rect) {
	if !r.Valid() {
		return
	}
	in.mu.Lock()
	in.mon = r
	in.mu.Unlock()
}

func (in *Injector) move(x, y float32) (Event, error) {
	primary, virt, err := in.s.Screens()
	if err != nil {
		return Event{}, err
	}
	in.mu.Lock()
	mon := in.mon
	in.mu.Unlock()
	if !mon.Valid() {
		mon = primary
	}
	return moveEvent(x, y, mon, virt), nil
}

// Motion moves the pointer.
func (in *Injector) Motion(x, y float32) error {
	ev, err := in.move(x, y)
	if err != nil {
		return err
	}
	return in.s.Send([]Event{ev})
}

// Button moves to (x, y) and then presses or releases buttons according to the difference from the previous state.
func (in *Injector) Button(x, y float32, buttons uint8) error {
	ev, err := in.move(x, y)
	if err != nil {
		return err
	}
	in.mu.Lock()
	prev := in.buttons
	in.mu.Unlock()
	if err := in.s.Send(append([]Event{ev}, buttonEvents(prev, buttons)...)); err != nil {
		return err
	}
	in.mu.Lock()
	in.buttons = buttons
	in.mu.Unlock()
	return nil
}

// ReleasesOnly reports whether changing the pressed buttons to buttons releases at least one and presses none.
func (in *Injector) ReleasesOnly(buttons uint8) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return buttons&^in.buttons == 0 && buttons != in.buttons
}

// Wheel moves to (x, y) and then turns the wheel (vertical first, then horizontal).
func (in *Injector) Wheel(x, y float32, dx, dy int16) error {
	ev, err := in.move(x, y)
	if err != nil {
		return err
	}
	return in.s.Send(append([]Event{ev}, wheelEvents(dx, dy)...))
}

// Key presses or releases a key by its scan code. Codes missing from the table are ignored (logged only).
// Repeated presses (the client's key repeat) are passed on: Windows does not repeat injected keys by itself.
// Releases of keys that are not down are dropped.
func (in *Injector) Key(code string, down bool) error {
	k, ok := scancode.Lookup(code)
	if !ok {
		in.log.Warn("key not in the conversion table; ignoring it", "code", LogName(code))
		return nil
	}
	in.mu.Lock()
	_, held := in.keys[code]
	unheld := in.releaseUnheld
	in.mu.Unlock()
	if !down && !held && !unheld {
		return nil
	}
	if err := in.s.Send([]Event{keyEvent(k, down)}); err != nil {
		return err
	}
	in.mu.Lock()
	if down {
		in.keys[code] = k
	} else {
		delete(in.keys, code)
	}
	in.mu.Unlock()
	return nil
}

// Unicode types text as Unicode key events (the `keyevent` text method), one character (its press and release, both
// halves of a surrogate pair) per SendInput call with pace between characters. Some applications (the Windows 11
// Notepad) read the character of a Unicode key event later than the event is handled, so when the events come faster
// than that, the characters still waiting all become the last one sent. Before each character after the first, stop
// is called; if it returns true, the rest is dropped (the input desktop changed while typing).
func (in *Injector) Unicode(text string, pace time.Duration, stop func() bool) error {
	ev := UnicodeEvents(text)
	defer clear(ev)
	for i, n := 0, 0; i < len(ev); i += n {
		n = charEvents(ev[i:])
		if i > 0 {
			in.sleep(pace)
			if stop != nil && stop() {
				return nil
			}
		}
		if err := in.s.Send(ev[i : i+n]); err != nil {
			return err
		}
	}
	return nil
}

// charEvents returns how many events at the start of ev type one character: a press and a release, or two of each
// for a surrogate pair.
func charEvents(ev []Event) int {
	if len(ev) >= 4 && ev[0].Flags&KeyUnicode != 0 && utf16.IsSurrogate(rune(ev[0].Scan)) {
		return 4
	}
	return min(2, len(ev))
}

// Paste presses the paste keys (Ctrl+V) after the caller has put the text on the clipboard (the `clipboard` method).
func (in *Injector) Paste() error {
	in.mu.Lock()
	_, l := in.keys["ControlLeft"]
	_, r := in.keys["ControlRight"]
	in.mu.Unlock()
	return in.s.Send(pasteEvents(l || r))
}

// TypeSecure types text as scan-code keystrokes on the host's layout (secure input scenes). If any character cannot
// be typed, nothing is typed and ErrUntypeable is returned. Nothing is logged, and errors carry no information about
// the text; the event list is cleared after use.
func (in *Injector) TypeSecure(text string, lookup KeyLookup) error {
	in.mu.Lock()
	var held []scancode.Key
	for _, c := range []string{"ShiftLeft", "ShiftRight"} {
		if k, ok := in.keys[c]; ok {
			held = append(held, k)
		}
	}
	in.mu.Unlock()
	ev, err := SecureEvents(text, lookup, in.s.CapsLock(), held)
	if err != nil {
		return err
	}
	serr := in.s.Send(ev)
	clear(ev)
	if errors.Is(serr, ErrNotNow) {
		return fmt.Errorf("%w: %w", errTyping, ErrNotNow)
	}
	if serr != nil {
		return errTyping
	}
	return nil
}

// ReleaseAll releases all pressed keys and buttons and returns what was released (e.g. "keys=[ShiftLeft]
// buttons=[left]"; character keys are masked).
func (in *Injector) ReleaseAll() string {
	in.mu.Lock()
	codes := make([]string, 0, len(in.keys))
	for c := range in.keys {
		codes = append(codes, c)
	}
	slices.Sort(codes)
	var ev []Event
	names := make([]string, 0, len(codes))
	for _, c := range codes {
		ev = append(ev, keyEvent(in.keys[c], false))
		names = append(names, LogName(c))
	}
	buttons := in.buttons
	var bnames []string
	for i, b := range buttonFlags {
		if buttons&(1<<i) != 0 {
			bnames = append(bnames, b.name)
		}
	}
	ev = append(ev, buttonEvents(buttons, 0)...)
	clear(in.keys)
	in.buttons = 0
	in.mu.Unlock()
	if len(ev) > 0 {
		if err := in.s.Send(ev); err != nil {
			level := slog.LevelWarn
			if errors.Is(err, ErrNotNow) {
				level = slog.LevelDebug // other users can read the event log: it would tell when the screen was locked
			}
			in.log.Log(context.Background(), level, "releasing keys and buttons failed", "err", err)
		}
	}
	return fmt.Sprintf("keys=[%s] buttons=[%s]", strings.Join(names, ","), strings.Join(bnames, ","))
}

// LogName returns code for logs: keys that do not type characters keep their name, character keys (letters, digits,
// symbols, Space) are masked so that what was typed never reaches a log.
func LogName(code string) string {
	switch {
	case strings.HasPrefix(code, "Shift"), strings.HasPrefix(code, "Control"), strings.HasPrefix(code, "Alt"),
		strings.HasPrefix(code, "Meta"), strings.HasPrefix(code, "Arrow"), strings.HasPrefix(code, "Page"),
		strings.HasPrefix(code, "Audio"), strings.HasPrefix(code, "Media"), strings.HasPrefix(code, "Browser"):
		return code
	case len(code) >= 2 && len(code) <= 3 && code[0] == 'F' && code[1] >= '1' && code[1] <= '9':
		return code
	}
	switch code {
	case "CapsLock", "Tab", "Enter", "Escape", "Backspace", "Delete", "Insert", "Home", "End", "ContextMenu",
		"NumLock", "ScrollLock", "Pause", "PrintScreen", "Convert", "NonConvert", "KanaMode", "Lang1", "Lang2":
		return code
	}
	return "(character)"
}

// IsUntypeable reports whether err means the text could not be typed on the host's layout.
func IsUntypeable(err error) bool { return errors.Is(err, ErrUntypeable) }
