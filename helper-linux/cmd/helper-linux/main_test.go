package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeSession is a fake screen sharing session (it records clipboard writes and keys).
type fakeSession struct {
	mu     sync.Mutex
	clip   []string // text written to the clipboard, in order
	owned  backend.ClipContent
	own    bool
	keys   []string
	done   chan struct{} // closed to simulate a session closed from outside
	closed bool

	doneAtClose bool          // closed from outside just when it is closed here
	hold        chan struct{} // Close takes until this is closed (nil: no time)
}

func (f *fakeSession) Stream() backend.Stream {
	return backend.Stream{Width: 1536, Height: 960, PointerWidth: 2560, PointerHeight: 1600}
}
func (f *fakeSession) MotionAbs(x, y float64) error           { return nil }
func (f *fakeSession) Button(int32, bool) error               { return nil }
func (f *fakeSession) AxisDiscrete(backend.Axis, int32) error { return nil }
func (f *fakeSession) AxisSmooth(dx, dy float64) error        { return nil }
func (f *fakeSession) Key(k uint32, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, fmt.Sprintf("%d %v", k, down))
	return nil
}
func (f *fakeSession) takeKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.keys
	f.keys = nil
	return k
}
func (f *fakeSession) Done() <-chan struct{} { return f.done }
func (f *fakeSession) Close() error {
	f.mu.Lock()
	hold := f.hold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	if f.doneAtClose && !f.closed {
		close(f.done)
	}
	f.closed = true
	f.mu.Unlock()
	return nil
}
func (f *fakeSession) ClipboardEnabled() bool { return true }
func (f *fakeSession) SetClipboard(c backend.ClipContent) (<-chan struct{}, error) {
	f.mu.Lock()
	f.clip = append(f.clip, string(c.Types["text/plain"]))
	f.owned, f.own = c, true
	f.mu.Unlock()
	ch := make(chan struct{})
	close(ch)
	return ch, nil
}
func (f *fakeSession) OwnedClipboard() (backend.ClipContent, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owned, f.own
}
func (f *fakeSession) ReadClipboard(context.Context, string, int64) ([]byte, error) {
	return nil, errors.New("nothing")
}
func (f *fakeSession) WatchClipboard(func(bool, []string)) {}
func (f *fakeSession) ClearClipboard(_ time.Duration, all bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.own || f.owned.Empty() || (f.owned.Shared && !all) {
		return false, nil
	}
	f.clip = append(f.clip, "")
	f.owned = backend.TextContent("", false)
	return true, nil
}

// fakeReg is a fake connection that registered the IBus engine (it records committed text).
type fakeReg struct {
	global  string
	commits []string
}

func (r *fakeReg) GlobalEngine() (string, error)  { return r.global, nil }
func (r *fakeReg) SetGlobalEngine(n string) error { r.global = n; return nil }
func (r *fakeReg) WaitFocus(time.Duration) bool   { return true }
func (r *fakeReg) Focused() bool                  { return true }
func (r *fakeReg) Commit(t string) error          { r.commits = append(r.commits, t); return nil }
func (r *fakeReg) Alive() bool                    { return true }
func (r *fakeReg) Close() error                   { return nil }

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func newTestHelper(t *testing.T, textMethod string, reg *fakeReg, connErr error) *helper {
	h := &helper{log: discard, paste: []uint32{29, 47}, textMethod: textMethod}
	if textMethod != "clipboard" {
		h.keeper = &ibus.Keeper{
			Connect: func(func(string)) (ibus.Registered, error) {
				if connErr != nil {
					return nil, connErr
				}
				return reg, nil
			},
			Dial:  func() (ibus.Plain, error) { return nil, errors.New("not used") },
			State: filepath.Join(t.TempDir(), "ibus-engine-before"),
			Log:   discard, EnsureTries: 1, EnsureInterval: time.Millisecond,
		}
	}
	return h
}

func newTestCapture(h *helper, s *fakeSession) *capture {
	cp := &capture{in: inject.New(s, discard, h.paste)}
	h.setupText(cp)
	return cp
}

// The default is the IBus method. Switching selects the clipboard method, and switching back returns to IBus
func TestTextMethodSwitch(t *testing.T) {
	reg := &fakeReg{global: "xkb:jp::jpn"}
	h := newTestHelper(t, "auto", reg, nil)
	s := &fakeSession{}
	cp := newTestCapture(h, s)
	if cp.method != ipc.TextMethodIBus || !slices.Equal(cp.methods, []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}) {
		t.Fatalf("default %s %v", cp.method, cp.methods)
	}
	if reg.global != ibus.EngineName {
		t.Fatalf("engine was not switched: %s", reg.global)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(cp.in.Text("one"))
	h.setTextMethod(cp, ipc.TextMethodClipboard)
	must(cp.in.Text("two"))
	h.setTextMethod(cp, ipc.TextMethodIBus)
	must(cp.in.Text("three"))
	// Switching back to IBus clears the clipboard written for committed text
	if !slices.Equal(reg.commits, []string{"one", "three"}) || !slices.Equal(s.clip, []string{"two", ""}) {
		t.Fatalf("IBus %v clipboard %v", reg.commits, s.clip)
	}
	// Unknown or unusable methods are ignored
	h.setTextMethod(cp, "xim")
	if cp.method != ipc.TextMethodIBus {
		t.Fatal(cp.method)
	}
	// Stopping restores the engine (the connection is not closed)
	if err := h.keeper.Stop(); err != nil || reg.global != "xkb:jp::jpn" {
		t.Fatalf("%v %s", err, reg.global)
	}
}

// Stopping screen sharing clears the clipboard written for committed text (nothing happens if nothing was written)
type streamSession struct {
	fakeSession
	st backend.Stream
}

func (s *streamSession) Stream() backend.Stream { return s.st }
func (s *streamSession) AxisSmooth(dx, dy float64) error {
	s.keys = append(s.keys, fmt.Sprintf("scroll %v %v", dx, dy))
	return nil
}

// Without a real screen the virtual keyboard and pointer are there before the first key and tap; a real screen is not
// woken up
func TestAddDevices(t *testing.T) {
	press := []string{"240 true", "240 false", "scroll 0 0"}
	for _, c := range []struct {
		st   backend.Stream
		want []string
	}{
		{backend.Stream{Name: "virtual monitor 1280x720", Virtual: true}, press},
		{backend.Stream{Name: "Meta-0"}, press},
		{backend.Stream{Name: "eDP-1"}, nil},
	} {
		s := &streamSession{st: c.st}
		(&helper{log: slog.New(slog.NewTextHandler(io.Discard, nil))}).addDevices(s)
		if got := s.takeKeys(); !slices.Equal(got, c.want) {
			t.Errorf("%s: input %v, want %v", c.st.Name, got, c.want)
		}
	}
}

func TestStopCaptureClearsClipboard(t *testing.T) {
	for _, wrote := range []bool{false, true} {
		h := newTestHelper(t, "clipboard", nil, nil)
		s := &fakeSession{}
		cp := newTestCapture(h, s)
		if wrote {
			if err := cp.in.Text("secret"); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan struct{})
		close(done)
		cp.cancel, cp.encDone, cp.sess = func() {}, done, s
		h.stopCapture(cp, endedByHelper, "test", false)
		want := []string{}
		if wrote {
			want = []string{"secret", ""}
		}
		if !slices.Equal(s.clip, want) && !(len(want) == 0 && len(s.clip) == 0) {
			t.Fatalf("wrote %v: clipboard %q", wrote, s.clip)
		}
	}
}

// What was held when screen sharing stops is not logged after input from the key-input field
func TestStopCaptureLogsNoKeyFieldInput(t *testing.T) {
	for _, private := range []bool{false, true} {
		var out bytes.Buffer
		h := newTestHelper(t, "clipboard", nil, nil)
		h.log = slog.New(slog.NewTextHandler(&out, nil))
		s := &fakeSession{}
		cp := newTestCapture(h, s)
		if err := cp.in.Key("ShiftLeft", true); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		close(done)
		cp.cancel, cp.encDone, cp.sess = func() {}, done, s
		h.stopCapture(cp, endedByHelper, "test", private)
		if got := strings.Contains(out.String(), "ShiftLeft"); got == private {
			t.Fatalf("private %v: %s", private, out.String())
		}
	}
}

// Where IBus is not usable, only the clipboard method is available (IBus is not selected even when requested)
func TestTextMethodIBusUnavailable(t *testing.T) {
	h := newTestHelper(t, "auto", nil, errors.New("no IBus"))
	s := &fakeSession{}
	cp := newTestCapture(h, s)
	if cp.method != ipc.TextMethodClipboard || !slices.Equal(cp.methods, []string{ipc.TextMethodClipboard}) {
		t.Fatalf("%s %v", cp.method, cp.methods)
	}
	h.setTextMethod(cp, ipc.TextMethodIBus)
	if cp.method != ipc.TextMethodClipboard {
		t.Fatal(cp.method)
	}
	if err := cp.in.Text("a"); err != nil || !slices.Equal(s.clip, []string{"a"}) {
		t.Fatalf("%v %v", err, s.clip)
	}
	if err := (&ipc.Control{Kind: ipc.CtrlTextMethod, Method: cp.method, Methods: cp.methods}).Validate(); err != nil {
		t.Fatal(err)
	}
}

// Fixed -text-method clipboard / ibus
func TestTextMethodFixed(t *testing.T) {
	cp := newTestCapture(newTestHelper(t, "clipboard", nil, nil), &fakeSession{})
	if cp.method != ipc.TextMethodClipboard || len(cp.methods) != 1 {
		t.Fatalf("%s %v", cp.method, cp.methods)
	}
	reg := &fakeReg{global: "xkb:jp::jpn"}
	h := newTestHelper(t, "ibus", reg, nil)
	s := &fakeSession{}
	cp = newTestCapture(h, s)
	h.setTextMethod(cp, ipc.TextMethodClipboard) // fixed ibus never switches to the clipboard
	if err := cp.in.Text("i"); err != nil || len(s.clip) != 0 || !slices.Equal(reg.commits, []string{"i"}) {
		t.Fatalf("%v %v %v", err, s.clip, reg.commits)
	}
}

func TestParseSize(t *testing.T) {
	if w, h, err := parseSize("1280x720"); err != nil || w != 1280 || h != 720 {
		t.Fatalf("%d %d %v", w, h, err)
	}
	if w, h, err := parseSize(defaultVirtualSize); err != nil || w == 0 || h == 0 {
		t.Fatalf("default %d %d %v", w, h, err)
	}
	for _, v := range []string{"", "1280", "1280x", "x720", "1280x720x1", "1281x720", "100x100", "7680x4320", "-1280x720", "1280X720", " 1280x720"} {
		if _, _, err := parseSize(v); err == nil {
			t.Errorf("%q should be rejected", v)
		}
	}
}
