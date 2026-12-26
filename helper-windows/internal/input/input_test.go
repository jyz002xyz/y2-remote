package input

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/scancode"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/keychars"
)

func TestToVirtualDesk(t *testing.T) {
	single := Rect{Width: 1920, Height: 1080}
	for _, tc := range []struct {
		x, y       float32
		mon, virt  Rect
		wantX, wan int32
	}{
		{0, 0, single, single, 0, 0},
		{1, 1, single, single, 65535, 65535},
		{0.5, 0.5, single, single, 32785, 32798}, // 960*65535/1919, 540*65535/1079 rounded
		{-1, 2, single, single, 0, 65535},
		// second monitor to the right of the primary
		{0, 0, Rect{Left: 1920, Width: 1280, Height: 1024}, Rect{Width: 3200, Height: 1080}, 39333, 0},
		{1, 1, Rect{Left: 1920, Width: 1280, Height: 1024}, Rect{Width: 3200, Height: 1080}, 65535, 62134},
		// monitor to the left of the primary (negative virtual-desktop origin)
		{0, 0, Rect{Left: -1280, Width: 1280, Height: 1024}, Rect{Left: -1280, Width: 3200, Height: 1080}, 0, 0},
		{1, 0, Rect{Left: -1280, Width: 1280, Height: 1024}, Rect{Left: -1280, Width: 3200, Height: 1080}, 26202, 0},
	} {
		x, y := ToVirtualDesk(tc.x, tc.y, tc.mon, tc.virt)
		if x != tc.wantX || y != tc.wan {
			t.Errorf("ToVirtualDesk(%v, %v, %+v, %+v) = %d, %d; want %d, %d", tc.x, tc.y, tc.mon, tc.virt, x, y, tc.wantX, tc.wan)
		}
	}
	nan := float32(0)
	nan = nan / nan
	if x, y := ToVirtualDesk(nan, nan, single, single); x != 0 || y != 0 {
		t.Errorf("NaN = %d, %d", x, y)
	}
	if x, y := ToVirtualDesk(0.5, 0.5, single, Rect{Width: 1, Height: 1}); x != 0 || y != 0 {
		t.Errorf("degenerate virtual desktop = %d, %d", x, y)
	}
}

func TestButtonAndWheelEvents(t *testing.T) {
	ev := buttonEvents(0, ipc.ButtonLeft|ipc.ButtonForward)
	want := []Event{{Mouse: true, Flags: MouseLeftDown}, {Mouse: true, Data: XButton2, Flags: MouseXDown}}
	if !slices.Equal(ev, want) {
		t.Fatalf("buttons = %+v", ev)
	}
	ev = buttonEvents(ipc.ButtonLeft|ipc.ButtonBack, ipc.ButtonRight)
	want = []Event{{Mouse: true, Flags: MouseLeftUp}, {Mouse: true, Flags: MouseRightDown}, {Mouse: true, Data: XButton1, Flags: MouseXUp}}
	if !slices.Equal(ev, want) {
		t.Fatalf("buttons = %+v", ev)
	}
	ev = wheelEvents(-240, 120)
	if len(ev) != 2 || int32(ev[0].Data) != -120 || ev[0].Flags != MouseWheel || int32(ev[1].Data) != -240 || ev[1].Flags != MouseHWheel {
		t.Fatalf("wheel = %+v", ev)
	}
}

// TestHasUnicode: only keyboard events count as Unicode. A left button release has the value of KEYEVENTF_UNICODE in
// the same Flags field; counting it kept the secure helper from finishing clicks on the secure desktop (D25 regression).
func TestHasUnicode(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   []Event
		want bool
	}{
		{"left release", buttonEvents(ipc.ButtonLeft, 0), false},
		{"every button press and release", append(buttonEvents(0, 0x1f), buttonEvents(0x1f, 0)...), false},
		{"wheel", wheelEvents(-120, 120), false},
		{"absolute move", []Event{{Mouse: true, Flags: MouseMove | MouseAbsolute | MouseVirtualDsk}}, false},
		{"scan-code key", []Event{{Scan: 0x1e, Flags: KeyScanCode}, {Scan: 0x1e, Flags: KeyScanCode | KeyUp}}, false},
		{"unicode text", UnicodeEvents("a"), true},
		{"click then text", append(buttonEvents(ipc.ButtonLeft, 0), UnicodeEvents("a")...), true},
	} {
		if got := HasUnicode(tc.ev); got != tc.want {
			t.Errorf("%s: HasUnicode(%+v) = %v, want %v", tc.name, tc.ev, got, tc.want)
		}
	}
	if !buttonEvents(ipc.ButtonLeft, 0)[0].Mouse || buttonEvents(ipc.ButtonLeft, 0)[0].Flags&KeyUnicode == 0 {
		t.Fatal("the test no longer covers a mouse event whose flags overlap KEYEVENTF_UNICODE")
	}
}

func TestOnlyReleases(t *testing.T) {
	move := Event{Mouse: true, Flags: MouseMove | MouseAbsolute | MouseVirtualDsk}
	keyUp := Event{Scan: 0x5b, Flags: KeyScanCode | KeyExtended | KeyUp}
	unicode := UnicodeEvents("a")
	for _, tc := range []struct {
		name string
		ev   []Event
		want bool
	}{
		{"nothing", nil, false},
		{"key release", []Event{keyUp}, true},
		{"every button release with the move to it", append([]Event{move}, buttonEvents(0x1f, 0)...), true},
		{"move alone", []Event{move}, false},
		{"two moves", []Event{move, move}, false},
		{"release_all: keys and buttons", append([]Event{keyUp}, buttonEvents(ipc.ButtonLeft|ipc.ButtonRight, 0)...), true},
		{"key press", []Event{{Scan: 0x1e, Flags: KeyScanCode}}, false},
		{"key press and release", []Event{{Scan: 0x1e, Flags: KeyScanCode}, {Scan: 0x1e, Flags: KeyScanCode | KeyUp}}, false},
		{"unicode release half", unicode[1:], false},
		{"button press", append([]Event{move}, buttonEvents(0, ipc.ButtonLeft)...), false},
		{"press of one button, release of another", buttonEvents(ipc.ButtonLeft, ipc.ButtonRight), false},
		{"wheel", wheelEvents(-120, 0), false},
		{"relative move", []Event{{Mouse: true, DX: 5, Flags: MouseMove}}, false},
	} {
		if got := OnlyReleases(tc.ev); got != tc.want {
			t.Errorf("%s: OnlyReleases(%+v) = %v, want %v", tc.name, tc.ev, got, tc.want)
		}
	}
}

func TestReleasesOnly(t *testing.T) {
	in := &Injector{buttons: ipc.ButtonLeft | ipc.ButtonRight}
	for buttons, want := range map[uint8]bool{
		0:                                 true,
		ipc.ButtonLeft:                    true,
		ipc.ButtonLeft | ipc.ButtonRight:  false, // nothing changes: only a move
		ipc.ButtonLeft | ipc.ButtonMiddle: false,
	} {
		if got := in.ReleasesOnly(buttons); got != want {
			t.Errorf("ReleasesOnly(%#x) = %v", buttons, got)
		}
	}
	if (&Injector{}).ReleasesOnly(0) {
		t.Error("no button is down, but a move counts as a release")
	}
}

func TestUnicodeEvents(t *testing.T) {
	ev := UnicodeEvents("aあ😀\n\x01")
	var units []uint16
	for i, e := range ev {
		if e.Flags&KeyUnicode == 0 {
			continue
		}
		up := e.Flags&KeyUp != 0
		if up != (i%2 == 1) {
			t.Fatalf("event %d: press/release order wrong: %+v", i, ev)
		}
		if !up {
			units = append(units, e.Scan)
		}
	}
	if !slices.Equal(units, []uint16{'a', 0x3042, 0xd83d, 0xde00}) {
		t.Fatalf("units %x", units)
	}
	last := ev[len(ev)-2:]
	if last[0] != keyEvent(keyEnter, true) || last[1] != keyEvent(keyEnter, false) {
		t.Fatalf("newline: %+v (control characters must be dropped)", last)
	}
	if len(UnicodeEvents("\x00\x7f\u0085")) != 0 {
		t.Fatal("control characters typed")
	}
}

func lookupFor(layout string) KeyLookup {
	return func(r rune) (string, bool, bool) {
		k, ok := keychars.Lookup(layout, r)
		return k.Code, k.Shift, ok
	}
}

// strokes renders key events as "+Code"/"-Code" for comparison.
func strokes(ev []Event) string {
	names := map[scancode.Key]string{}
	for _, c := range []string{"ShiftLeft", "ShiftRight", "KeyA", "KeyB", "Digit2", "Quote", "Semicolon", "Equal",
		"BracketLeft", "IntlYen", "IntlRo", "Enter", "Tab", "Minus", "Backslash", "Digit7"} {
		k, _ := scancode.Lookup(c)
		names[k] = c
	}
	var b strings.Builder
	for _, e := range ev {
		k := scancode.Key{Code: e.Scan, Extended: e.Flags&KeyExtended != 0}
		if e.Flags&KeyUp != 0 {
			b.WriteString("-")
		} else {
			b.WriteString("+")
		}
		n := names[k]
		if n == "" {
			n = "?"
		}
		b.WriteString(n + " ")
	}
	return strings.TrimSpace(b.String())
}

func TestSecureEvents(t *testing.T) {
	shiftR, _ := scancode.Lookup("ShiftRight")
	for _, tc := range []struct {
		layout, text string
		caps         bool
		held         []scancode.Key
		want         string
	}{
		{"us", "aB", false, nil, "+KeyA -KeyA +ShiftLeft +KeyB -KeyB -ShiftLeft"},
		{"us", "@", false, nil, "+ShiftLeft +Digit2 -Digit2 -ShiftLeft"},
		{"jp", "@", false, nil, "+BracketLeft -BracketLeft"},
		{"jp", "\"", false, nil, "+ShiftLeft +Digit2 -Digit2 -ShiftLeft"},
		{"us", "'", false, nil, "+Quote -Quote"},
		{"jp", "'", false, nil, "+ShiftLeft +Digit7 -Digit7 -ShiftLeft"},
		{"jp", "|", false, nil, "+ShiftLeft +IntlYen -IntlYen -ShiftLeft"},
		{"jp", "_", false, nil, "+ShiftLeft +IntlRo -IntlRo -ShiftLeft"},
		{"us", "a\n\t", false, nil, "+KeyA -KeyA +Enter -Enter +Tab -Tab"},
		// Caps Lock inverts Shift for letters only
		{"us", "aA@", true, nil, "+ShiftLeft +KeyA -KeyA -ShiftLeft +KeyA -KeyA +ShiftLeft +Digit2 -Digit2 -ShiftLeft"},
		// a Shift the user holds is released around unshifted characters
		{"us", "aB", false, []scancode.Key{shiftR}, "-ShiftRight +KeyA -KeyA +ShiftRight +KeyB -KeyB"},
	} {
		ev, err := SecureEvents(tc.text, lookupFor(tc.layout), tc.caps, tc.held)
		if err != nil {
			t.Errorf("%s %q: %v", tc.layout, tc.text, err)
			continue
		}
		if got := strokes(ev); got != tc.want {
			t.Errorf("%s %q caps=%v: %s; want %s", tc.layout, tc.text, tc.caps, got, tc.want)
		}
	}
	for _, text := range []string{"aあ", "パスワード", "pass€", "a\x00", "😀", "a\rb"} {
		ev, err := SecureEvents(text, lookupFor("us"), false, nil)
		if !errors.Is(err, ErrUntypeable) || ev != nil {
			t.Errorf("%q: %v %v", text, ev, err)
		}
		if strings.Contains(err.Error(), text) {
			t.Errorf("error reveals the text: %v", err)
		}
	}
	if _, err := SecureEvents("a", lookupFor("xx"), false, nil); !errors.Is(err, ErrUntypeable) {
		t.Errorf("unknown layout: %v", err)
	}
}

// fakeSender records the events sent.
type fakeSender struct {
	sent [][]Event
	fail error
	caps bool
}

func (f *fakeSender) Send(ev []Event) error {
	if f.fail != nil {
		return f.fail
	}
	f.sent = append(f.sent, slices.Clone(ev))
	return nil
}
func (f *fakeSender) Screens() (Rect, Rect, error) {
	return Rect{Width: 1920, Height: 1080}, Rect{Left: -1280, Width: 3200, Height: 1080}, nil
}
func (f *fakeSender) CapsLock() bool { return f.caps }

func newTestInjector(s Sender) (*Injector, *bytes.Buffer) {
	var logs bytes.Buffer
	return New(s, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))), &logs
}

func TestInjectorReleaseAll(t *testing.T) {
	fs := &fakeSender{}
	in, _ := newTestInjector(fs)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(in.Key("ShiftLeft", true))
	must(in.Key("KeyA", true))
	must(in.Key("KeyA", true))  // repeat is passed on
	must(in.Key("KeyB", false)) // not held: dropped
	must(in.Button(0.5, 0.5, ipc.ButtonLeft|ipc.ButtonBack))
	if n := len(fs.sent); n != 4 {
		t.Fatalf("%d sends, want 4", n)
	}
	got := in.ReleaseAll()
	if got != "keys=[(character),ShiftLeft] buttons=[left,back]" {
		t.Fatalf("ReleaseAll = %q", got)
	}
	last := fs.sent[len(fs.sent)-1]
	if len(last) != 4 || last[0].Flags&KeyUp == 0 || last[2].Flags != MouseLeftUp || last[3].Data != XButton1 {
		t.Fatalf("release events %+v", last)
	}
	if in.ReleaseAll() != "keys=[] buttons=[]" {
		t.Fatal("state not cleared")
	}
}

func TestInjectorMonitorMapping(t *testing.T) {
	fs := &fakeSender{}
	in, _ := newTestInjector(fs)
	if err := in.Motion(0, 0); err != nil {
		t.Fatal(err)
	}
	// primary monitor at 0,0 inside a virtual desktop starting at -1280
	if e := fs.sent[0][0]; e.DX != 26222 || e.DY != 0 || e.Flags != MouseMove|MouseAbsolute|MouseVirtualDsk {
		t.Fatalf("move %+v", e)
	}
	in.SetMonitor(Rect{Left: -1280, Width: 1280, Height: 1024})
	_ = in.Motion(0, 0)
	if e := fs.sent[1][0]; e.DX != 0 {
		t.Fatalf("move on the left monitor %+v", e)
	}
}

func TestTypeSecureKeepsNothing(t *testing.T) {
	fs := &fakeSender{}
	in, logs := newTestInjector(fs)
	if err := in.TypeSecure("Secret!1", lookupFor("us")); err != nil {
		t.Fatal(err)
	}
	if err := in.TypeSecure("秘密", lookupFor("jp")); !IsUntypeable(err) {
		t.Fatalf("untypeable: %v", err)
	}
	fs.fail = errors.New("blocked Secret")
	err := in.TypeSecure("Secret", lookupFor("us"))
	if err == nil || strings.Contains(err.Error(), "Secret") {
		t.Fatalf("send failure: %v", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("secure typing wrote logs: %q", logs.String())
	}
	_, _ = io.WriteString(io.Discard, "")
}

func TestUnicodeOneCharacterPerCall(t *testing.T) {
	fs := &fakeSender{}
	in, _ := newTestInjector(fs)
	var waits []time.Duration
	in.sleep = func(d time.Duration) { waits = append(waits, d) }
	if err := in.Unicode("aあ😀\nb", 40*time.Millisecond, nil); err != nil {
		t.Fatal(err)
	}
	// a, あ, the surrogate pair (one call), Enter, b
	var sizes []int
	for _, call := range fs.sent {
		sizes = append(sizes, len(call))
	}
	if !slices.Equal(sizes, []int{2, 2, 4, 2, 2}) {
		t.Fatalf("events per call %v", sizes)
	}
	if fs.sent[2][0].Scan != 0xD83D || fs.sent[2][2].Scan != 0xDE00 || fs.sent[2][1].Flags&KeyUp == 0 {
		t.Fatalf("surrogate pair %+v", fs.sent[2])
	}
	if len(waits) != 4 || waits[0] != 40*time.Millisecond {
		t.Fatalf("waits %v", waits)
	}

	// a single character is one call without waiting
	fs.sent, waits = nil, nil
	_ = in.Unicode("x", 40*time.Millisecond, nil)
	if len(fs.sent) != 1 || len(waits) != 0 {
		t.Fatalf("single character: %d calls, %d waits", len(fs.sent), len(waits))
	}

	// stop drops the rest
	fs.sent = nil
	calls := 0
	if err := in.Unicode("abcd", 0, func() bool { calls++; return calls == 2 }); err != nil {
		t.Fatal(err)
	}
	if len(fs.sent) != 2 {
		t.Fatalf("typed %d characters after stop", len(fs.sent))
	}

	// a failed call ends typing with the error
	fs.sent, fs.fail = nil, errors.New("blocked")
	if err := in.Unicode("ab", 0, nil); err == nil {
		t.Fatal("no error")
	}
}

func TestPasteAndLogName(t *testing.T) {
	fs := &fakeSender{}
	in, _ := newTestInjector(fs)
	_ = in.Paste()
	if strokes(fs.sent[0]) != "+? +? -? -?" || len(fs.sent[0]) != 4 {
		t.Fatalf("paste %+v", fs.sent[0])
	}
	_ = in.Key("ControlRight", true)
	_ = in.Paste()
	if len(fs.sent[2]) != 2 {
		t.Fatalf("paste while Ctrl is held %+v", fs.sent[2])
	}
	for code, want := range map[string]string{
		"ShiftLeft": "ShiftLeft", "F12": "F12", "Enter": "Enter", "KeyA": "(character)", "Digit1": "(character)",
		"Space": "(character)", "Fn": "(character)", "Quote": "(character)", "Numpad1": "(character)",
	} {
		if got := LogName(code); got != want {
			t.Errorf("LogName(%q) = %q, want %q", code, got, want)
		}
	}
}
