package inject

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
)

// fake is a backend that records the operations called as strings.
type fake struct {
	mu      sync.Mutex
	calls   []string
	serve   bool // treat SetClipboardText content as "handed out" immediately
	clip    string
	shared  bool
	owned   backend.ClipContent
	foreign bool // another application owns the clipboard
	failKey bool
	stream  *backend.Stream
}

func (f *fake) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fake) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *fake) Stream() backend.Stream {
	if f.stream != nil {
		return *f.stream
	}
	return backend.Stream{Width: 1536, Height: 960, PointerWidth: 1536, PointerHeight: 960}
}
func (f *fake) MotionAbs(x, y float64) error {
	f.rec(fmt.Sprintf("move %.1f,%.1f", x, y))
	return nil
}
func (f *fake) Button(b int32, down bool) error {
	f.rec(fmt.Sprintf("button %#x %v", b, down))
	return nil
}
func (f *fake) AxisDiscrete(a backend.Axis, steps int32) error {
	f.rec(fmt.Sprintf("discrete %d %d", a, steps))
	return nil
}
func (f *fake) AxisSmooth(dx, dy float64) error {
	f.rec(fmt.Sprintf("smooth %.2f,%.2f", dx, dy))
	return nil
}
func (f *fake) Key(k uint32, down bool) error {
	if f.failKey {
		return fmt.Errorf("failed")
	}
	f.rec(fmt.Sprintf("key %d %v", k, down))
	return nil
}
func (f *fake) ClipboardEnabled() bool { return true }
func (f *fake) SetClipboard(c backend.ClipContent) (<-chan struct{}, error) {
	t := string(c.Types["text/plain"])
	if c.Shared {
		f.rec("clip shared " + t)
	} else {
		f.rec("clip " + t)
	}
	f.clip, f.shared, f.owned = t, c.Shared, c
	ch := make(chan struct{})
	if f.serve {
		close(ch)
	}
	return ch, nil
}
func (f *fake) OwnedClipboard() (backend.ClipContent, bool) {
	return f.owned, f.owned.Types != nil && !f.foreign
}
func (f *fake) ReadClipboard(context.Context, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}
func (f *fake) WatchClipboard(func(bool, []string)) {}
func (f *fake) ClearClipboard(_ time.Duration, all bool) (bool, error) {
	if f.clip == "" || f.foreign || (f.shared && !all) {
		return false, nil
	}
	f.rec("clear")
	f.clip, f.shared = "", false
	return true, nil
}
func (f *fake) Done() <-chan struct{} { return nil }
func (f *fake) Close() error          { return nil }

func newInj(t *testing.T) (*Injector, *fake) {
	t.Helper()
	f := &fake{serve: true}
	paste, err := PasteKeys("ctrl+v")
	if err != nil {
		t.Fatal(err)
	}
	return New(f, slog.New(slog.NewTextHandler(io.Discard, nil)), paste), f
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

func TestToStream(t *testing.T) {
	cases := []struct {
		x, y   float32
		wx, wy float64
	}{
		{0, 0, 0, 0},
		{0.5, 0.5, 768, 480},
		{1, 1, 1535, 959}, // the bottom-right edge is pulled inside the monitor
		{-0.1, 2, 0, 959},
		{float32(math.NaN()), 0.25, 0, 240},
	}
	for _, c := range cases {
		x, y := ToStream(c.x, c.y, 1536, 960)
		if x != c.wx || y != c.wy {
			t.Errorf("(%v,%v): got (%v,%v) want (%v,%v)", c.x, c.y, x, y, c.wx, c.wy)
		}
	}
}

// When the video (1536x960, logical pixels) and the pointer range (2560x1600, mode size) differ, the range is used
func TestPointerUsesModeSize(t *testing.T) {
	f := &fake{stream: &backend.Stream{Width: 1536, Height: 960, PointerWidth: 2560, PointerHeight: 1600}}
	in := New(f, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err := in.Motion(0.3, 0.4); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 768.0,640.0"})
	if err := in.Motion(1, 1); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 2559.0,1599.0"})
	// Rotated (PointerExtent swapped width and height)
	f.stream = &backend.Stream{Width: 960, Height: 1536, PointerWidth: 1600, PointerHeight: 2560}
	if err := in.Motion(0.5, 0.25); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 800.0,640.0"})
}

func TestButtonDiff(t *testing.T) {
	in, f := newInj(t)
	if err := in.Button(0.5, 0.5, 1); err != nil { // press left
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 768.0,480.0", "button 0x110 true"})
	_ = in.Button(0.5, 0.5, 1|2) // press right too (left unchanged)
	eq(t, f.take(), []string{"move 768.0,480.0", "button 0x111 true"})
	_ = in.Button(0.25, 0.5, 2) // release left
	eq(t, f.take(), []string{"move 384.0,480.0", "button 0x110 false"})
	_ = in.Button(0.25, 0.5, 2|8|16) // back and forward
	eq(t, f.take(), []string{"move 384.0,480.0", "button 0x113 true", "button 0x114 true"})
}

func TestWheel(t *testing.T) {
	in, f := newInj(t)
	_ = in.Wheel(0, 0, 0, 240)
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 0 2"})
	_ = in.Wheel(0, 0, -120, 0)
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 1 -1"})
	_ = in.Wheel(0, 0, 30, -60) // fine amounts from trackpads, etc.
	eq(t, f.take(), []string{"move 0.0,0.0", "smooth 2.50,-5.00"})
	_ = in.Wheel(0, 0, 30, 120) // vertical in notches, horizontal as a continuous amount
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 0 1", "smooth 2.50,0.00"})
}

func TestKeyDedupAndUnknown(t *testing.T) {
	in, f := newInj(t)
	_ = in.Key("ShiftLeft", true)
	_ = in.Key("KeyA", true)
	_ = in.Key("KeyA", true) // client key repeat -> dropped
	_ = in.Key("KeyA", false)
	_ = in.Key("KeyA", false) // release of a key that is not down -> dropped
	_ = in.Key("Unidentified", true)
	_ = in.Key("ShiftLeft", false)
	eq(t, f.take(), []string{"key 42 true", "key 30 true", "key 30 false", "key 42 false"})
}

func TestKeyErrorDoesNotTrack(t *testing.T) {
	in, f := newInj(t)
	f.failKey = true
	if err := in.Key("KeyA", true); err == nil {
		t.Fatal("should be an error")
	}
	f.failKey = false
	if got := in.ReleaseAll(); got != "keys=[] buttons=[]" {
		t.Fatalf("a failed press must not be tracked: %s", got)
	}
}

func TestReleaseAll(t *testing.T) {
	in, f := newInj(t)
	_ = in.Key("ShiftLeft", true)
	_ = in.Key("KeyB", true)
	_ = in.Button(0, 0, 1|4)
	f.take()
	got := in.ReleaseAll()
	// Character keys are masked (so passwords do not end up in logs). Names are sorted, so the masked name comes first
	if got != "keys=["+keymap.MaskedKey+",ShiftLeft] buttons=[left,middle]" {
		t.Fatalf("released: %s", got)
	}
	eq(t, f.take(), []string{"key 42 false", "key 48 false", "button 0x110 false", "button 0x112 false"})
	if got := in.ReleaseAll(); got != "keys=[] buttons=[]" {
		t.Fatalf("the second call should be empty: %s", got)
	}
	if c := f.take(); len(c) != 0 {
		t.Fatalf("the second call should inject nothing: %q", c)
	}
	// After releasing, the same key can be pressed again
	_ = in.Key("KeyB", true)
	eq(t, f.take(), []string{"key 48 true"})
}

func TestTextPaste(t *testing.T) {
	in, f := newInj(t)
	// Japanese committed text is the main use case, so it is used as test data on purpose
	if err := in.Text("日本語"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"clip 日本語", "key 29 true", "key 47 true", "key 47 false", "key 29 false"})

	// If Ctrl is held down, Ctrl is not pressed or released (so the user's Ctrl is not released)
	_ = in.Key("ControlLeft", true)
	f.take()
	_ = in.Text("a")
	eq(t, f.take(), []string{"clip a", "key 47 true", "key 47 false"})
	if got := in.ReleaseAll(); got != "keys=[ControlLeft] buttons=[]" {
		t.Fatalf("Ctrl should still be down: %s", got)
	}
}

// Content put there by clipboard sharing is put back right after a committed-text paste; content of another owner is
// not read or restored
func TestTextPasteRestoresSharedContent(t *testing.T) {
	in, f := newInj(t)
	if _, err := f.SetClipboard(backend.TextContent("shared", true)); err != nil {
		t.Fatal(err)
	}
	f.take()
	if err := in.Text("x"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"clip x", "key 29 true", "key 47 true", "key 47 false", "key 29 false", "clip shared shared"})
	// Committed text itself is not restored
	_ = in.Text("y")
	eq(t, f.take()[0:1], []string{"clip y"})
	if f.clip != "shared" {
		// the previous content was the restored shared content, so it is put back again
		t.Fatalf("clipboard %q", f.clip)
	}
	f.owned = backend.TextContent("committed", false)
	f.clip, f.shared = "committed", false
	_ = in.Text("z")
	if c := f.take(); c[len(c)-1] != "key 29 false" {
		t.Fatalf("committed text was restored: %q", c)
	}
	// Another application's content: not restored
	f.owned, f.foreign = backend.TextContent("shared", true), true
	_ = in.Text("w")
	if c := f.take(); c[len(c)-1] != "key 29 false" {
		t.Fatalf("restored although another application owns the clipboard: %q", c)
	}
}

func TestClearClipboardRules(t *testing.T) {
	in, f := newInj(t)
	_, _ = f.SetClipboard(backend.TextContent("shared", true))
	if ok, _ := in.ClearClipboard(false); ok {
		t.Fatal("switching methods cleared shared content")
	}
	if ok, _ := in.ClearClipboard(true); !ok {
		t.Fatal("stopping did not clear shared content (D12)")
	}
	_, _ = f.SetClipboard(backend.TextContent("x", false))
	f.foreign = true
	if ok, _ := in.ClearClipboard(true); ok {
		t.Fatal("cleared content of another owner")
	}
}

var testKeys = map[rune]struct {
	code  string
	shift bool
}{'a': {"KeyA", false}, 'A': {"KeyA", true}, '@': {"BracketLeft", false}, '"': {"Digit2", true}}

func testLookup(r rune) (string, bool, bool) {
	k, ok := testKeys[r]
	return k.code, k.shift, ok
}

func TestTypeText(t *testing.T) {
	in, f := newInj(t)
	if err := in.TypeText("aA@\"\n\t", testLookup); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{
		"key 30 true", "key 30 false",
		"key 42 true", "key 30 true", "key 30 false", "key 42 false",
		"key 26 true", "key 26 false",
		"key 42 true", "key 3 true", "key 3 false", "key 42 false",
		"key 28 true", "key 28 false",
		"key 15 true", "key 15 false",
	})
	// One untypeable character: nothing is typed
	if err := in.TypeText("aあa", testLookup); !errors.Is(err, ErrUntypeable) {
		t.Fatalf("err %v", err)
	}
	eq(t, f.take(), nil)
	if strings.Contains(ErrUntypeable.Error(), "あ") {
		t.Fatal("error carries the text")
	}
	// A Shift the user holds is released around unshifted characters and kept for shifted ones
	_ = in.Key("ShiftLeft", true)
	f.take()
	_ = in.TypeText("aA", testLookup)
	eq(t, f.take(), []string{"key 42 false", "key 30 true", "key 30 false", "key 42 true", "key 30 true", "key 30 false"})
	// Keys typed this way are not left pressed
	if got := in.ReleaseAll(); got != "keys=[ShiftLeft] buttons=[]" {
		t.Fatalf("held %s", got)
	}
}

func TestTextWaitsForServe(t *testing.T) {
	in, f := newInj(t)
	f.serve = false
	old := ServeWait
	ServeWait = 50 * time.Millisecond
	defer func() { ServeWait = old }()
	start := time.Now()
	if err := in.Text("x"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 50*time.Millisecond {
		t.Fatalf("returned without waiting for the content to be received: %v", d)
	}
}

func TestPasteKeys(t *testing.T) {
	cases := map[string][]uint32{
		"ctrl+v":       {29, 47},
		"Ctrl+Shift+V": {29, 42, 47},
		"shift+insert": {42, 110},
	}
	for spec, want := range cases {
		got, err := PasteKeys(spec)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v want %v", spec, got, err, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "hyper+v", "ctrl+vv"} {
		if _, err := PasteKeys(bad); err == nil {
			t.Errorf("%q should be an error", bad)
		}
	}
}

type fakeCommitter struct {
	texts []string
	err   error
}

func (c *fakeCommitter) CommitText(t string) error {
	if c.err != nil {
		return c.err
	}
	c.texts = append(c.texts, t)
	return nil
}

// With IBus, neither the clipboard nor the paste keys are used
func TestTextUsesCommitter(t *testing.T) {
	in, f := newInj(t)
	c := &fakeCommitter{}
	in.SetTextCommitter(c)
	if err := in.Text("日本語"); err != nil {
		t.Fatal(err)
	}
	if len(c.texts) != 1 || c.texts[0] != "日本語" {
		t.Fatalf("committer: %v", c.texts)
	}
	eq(t, f.take(), nil)
	if f.clip != "" {
		t.Fatalf("touched the clipboard: %q", f.clip)
	}
	// Even if IBus fails, it does not switch to the clipboard (it returns an error)
	c.err = errors.New("no focus")
	if err := in.Text("x"); err == nil {
		t.Fatal("should return an error")
	}
	eq(t, f.take(), nil)
	// Setting it back to nil uses the fallback method (clipboard)
	in.SetTextCommitter(nil)
	f.serve = true
	if err := in.Text("fallback"); err != nil {
		t.Fatal(err)
	}
	if f.clip != "fallback" {
		t.Fatalf("fallback method: %q", f.clip)
	}
}
