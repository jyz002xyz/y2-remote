package ibus

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// A switch that ibus-daemon cancelled is asked for again, a few times; other errors are not
func TestRetryCancelled(t *testing.T) {
	defer func(d time.Duration) { cancelledWait = d }(cancelledWait)
	cancelledWait = 0
	cancelled := errors.New("Set global engine failed: Operation was cancelled")
	other := errors.New("Cannot find engine x")
	for _, c := range []struct {
		errs  []error // of the calls, in order; the last one repeats
		calls int
		want  error
	}{
		{[]error{nil}, 1, nil},
		{[]error{cancelled, cancelled, nil}, 3, nil},
		{[]error{cancelled}, 5, cancelled},
		{[]error{other}, 1, other},
		{[]error{cancelled, other}, 2, other},
	} {
		calls := 0
		err := retryCancelled(func() error {
			calls++
			return c.errs[min(calls, len(c.errs))-1]
		})
		if err != c.want || calls != c.calls {
			t.Errorf("%v: %v after %d calls", c.errs, err, calls)
		}
	}
}

// The serialized form must match the IBusEngineDesc returned by ibus-daemon (1.5.34)
func TestSignatures(t *testing.T) {
	// Japanese committed text is the main use of this engine, so it is used as test data on purpose
	if got := NewText("日本語").Signature().String(); got != "(sa{sv}sv)" {
		t.Errorf("IBusText: %s", got)
	}
	comp := NewComponent()
	if got := comp.Signature().String(); got != "(sa{sv}ssssssssavav)" {
		t.Errorf("IBusComponent: %s", got)
	}
	engines := comp.Value().(component).Engines
	if len(engines) != 1 {
		t.Fatal("there must be exactly one engine")
	}
	// The same form as ibus-daemon's GetEnginesByNames reply (anthy): 'IBusEngineDesc', a{sv}, 8 s, u, 8 s
	if got := engines[0].Signature().String(); got != "(sa{sv}ssssssssussssssss)" {
		t.Errorf("IBusEngineDesc: %s", got)
	}
	if n, err := EngineNameOf(dbus.MakeVariant([]any{"IBusEngineDesc", map[string]dbus.Variant{}, EngineName})); err != nil || n != EngineName {
		t.Errorf("EngineNameOf: %q %v", n, err)
	}
	if _, err := EngineNameOf(dbus.MakeVariant([]any{"IBusText", map[string]dbus.Variant{}, "x"})); err == nil {
		t.Error("anything other than IBusEngineDesc must be an error")
	}
	txt := NewText("あ").Value().(ibusText)
	if txt.Type != "IBusText" || txt.Text != "あ" || txt.Attrs.Signature().String() != "(sa{sv}av)" {
		t.Errorf("IBusText content: %+v", txt)
	}
}

func TestParseAddressFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x-unix-wayland-0")
	os.WriteFile(p, []byte("# This file is created by ibus-daemon, please do not modify it.\n# comment\nIBUS_ADDRESS=unix:path=/home/u/.cache/ibus/dbus-abc,guid=0123\nIBUS_DAEMON_PID=1234\n"), 0o600)
	addr, pid, err := ParseAddressFile(p)
	if err != nil || addr != "unix:path=/home/u/.cache/ibus/dbus-abc,guid=0123" || pid != 1234 {
		t.Errorf("%q %d %v", addr, pid, err)
	}
	os.WriteFile(p, []byte("IBUS_DAEMON_PID=1\n"), 0o600)
	if _, _, err := ParseAddressFile(p); err == nil {
		t.Error("no address must be an error")
	}
}

func init() { passwordHold = 0 } // TestPasswordHold sets it

func twoEngines() (b *Bus, e1, e2 *Engine) {
	b = &Bus{engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}
	e1, e2 = &Engine{path: "/e/1", b: b}, &Engine{path: "/e/2", b: b}
	b.engines[e1.path], b.engines[e2.path] = e1, e2
	return b, e1, e2
}

// The calls of ibus-daemon are handled in goroutines, so in any order: the result is that of the order they were sent in
func TestFocusInAnyOrder(t *testing.T) {
	type call struct {
		engine int
		in     bool
	}
	for _, c := range []struct {
		name  string
		calls []call
		want  int // the engine with the focus (0: none)
	}{
		{"out and in again", []call{{1, true}, {1, false}, {1, true}}, 1},
		{"in, out, in, out", []call{{1, true}, {1, false}, {1, true}, {1, false}}, 0},
		{"to the other engine", []call{{1, true}, {1, false}, {2, true}}, 2},
		{"the other engine first, then out of the old one", []call{{1, true}, {2, true}, {1, false}}, 2},
		{"there and back", []call{{1, true}, {1, false}, {2, true}, {2, false}, {1, true}}, 1},
	} {
		for _, first := range []uint32{1, 1<<32 - 2} { // serials wrap around, and 0 is not used
			var try func(order, left []int)
			try = func(order, left []int) {
				if len(left) > 0 {
					for i := range left {
						rest := append(slices.Clone(left[:i]), left[i+1:]...)
						try(append(slices.Clone(order), left[i]), rest)
					}
					return
				}
				b, e1, e2 := twoEngines()
				es := []*Engine{nil, e1, e2}
				for _, i := range order {
					serial := first + uint32(i)
					if serial < first {
						serial++
					}
					b.engineFocus(es[c.calls[i].engine], serial, c.calls[i].in)
				}
				if got := b.focusedLocked(); got != es[c.want] {
					t.Errorf("%s, handled in the order %v from serial %d: %v has the focus, want engine %d", c.name, order, first, got, c.want)
				}
			}
			all := make([]int, len(c.calls))
			for i := range all {
				all[i] = i
			}
			try(nil, all)
		}
	}
	// A FocusIn handled after its engine was destroyed
	b, e1, _ := twoEngines()
	delete(b.engines, e1.path)
	b.engineFocus(e1, 1, true)
	if b.Focused() {
		t.Error("a destroyed engine has the focus")
	}
}

func TestEngineKeysPassThroughAndFocus(t *testing.T) {
	b, e1, e2 := twoEngines()
	if handled, _ := e1.ProcessKeyEvent(0x61, 30, 0); handled {
		t.Error("keys must not be processed (passed through)")
	}
	if b.Focused() {
		t.Fatal("no focus initially")
	}
	b.engineFocus(e1, 1, true)
	if !b.Focused() || b.focusedLocked() != e1 {
		t.Fatal("e1 after FocusIn")
	}
	b.engineFocus(e2, 2, true)
	b.engineFocus(e1, 3, false) // FocusOut of an older engine does not clear e2's focus
	if b.focusedLocked() != e2 {
		t.Fatal("e2's focus should remain")
	}
	b.engineFocus(e2, 4, false)
	if b.Focused() {
		t.Fatal("no focus after FocusOut")
	}
	if v, _ := (engineProps{}).Get(engineIface, "FocusId"); v.Value() != false {
		t.Error("FocusId must be false")
	}
}

// WatchField is told about the focus of text fields: at once if one has it, at every change, not while looking for a
// password field, and nothing after it was stopped
func TestWatchField(t *testing.T) {
	b, e1, e2 := twoEngines()
	var got []bool
	want := func(step string, w ...bool) {
		t.Helper()
		if !slices.Equal(got, w) {
			t.Fatalf("%s: got %v want %v", step, got, w)
		}
		got = nil
	}
	watch := func(on bool) { got = append(got, on) }
	b.WatchField(watch)
	want("no field yet")
	b.engineFocus(e1, 1, true)
	want("into a field", true)
	b.engineFocus(e2, 2, true)
	b.engineFocus(e1, 3, false)
	want("to the next field")
	b.engineFocus(e2, 4, false)
	want("out of it", false)
	b.BeginLook()
	b.engineFocus(e1, 5, true)
	b.engineFocus(e1, 6, false)
	b.EndLook()
	want("only while looking")
	b.BeginLook()
	b.engineFocus(e1, 7, true)
	want("still looking")
	b.EndLook()
	want("after looking", true)
	b.WatchField(nil)
	b.engineFocus(e1, 8, false)
	want("stopped")
	b.engineFocus(e1, 9, true)
	b.WatchField(watch)
	want("one has it already", true)
}

// The password state follows the focused engine's content type purpose (8 password, 9 PIN)
func TestPasswordPurpose(t *testing.T) {
	b, e1, e2 := twoEngines()
	var got []bool
	b.WatchPassword(func(p bool) { got = append(got, p) })
	e1.setPurpose(1, PurposePassword) // not focused yet
	if b.Password() {
		t.Fatal("password without focus")
	}
	b.engineFocus(e1, 2, true)
	e1.setPurpose(3, 0) // free form
	e1.setPurpose(4, PurposePIN)
	b.engineFocus(e2, 5, true) // another field (free form) gets the focus
	e2.setPurpose(7, PurposePassword)
	e2.setPurpose(6, 0) // sent before the last one
	if !b.Password() {
		t.Error("an older call ended the password field")
	}
	b.engineFocus(e2, 8, false)
	want := []bool{true, false, true, false, true, false}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// Destroying the focused engine ends the password state
	b.engineFocus(e1, 9, true)
	e1.setPurpose(10, PurposePassword)
	if !b.Password() {
		t.Fatal("password expected")
	}
	b.mu.Lock()
	delete(b.engines, e1.path)
	b.lastIn = nil
	b.mu.Unlock()
	b.updatePassword()
	if b.Password() {
		t.Fatal("password after the engine went away")
	}
}

// The purpose comes as the property ContentType. Only the calls of ibus-daemon itself count
func TestContentTypeAndSenders(t *testing.T) {
	b, e, _ := twoEngines()
	props := engineProps{e}
	call := func(sender string) dbus.Message {
		return dbus.Message{Headers: map[dbus.HeaderField]dbus.Variant{dbus.FieldSender: dbus.MakeVariant(sender)}}
	}
	daemon, other := call("org.freedesktop.DBus"), call(":1.5")
	contentType := func(purpose uint32) dbus.Variant { return dbus.MakeVariant([]any{purpose, uint32(0)}) }
	set := func(m dbus.Message, iface, name string, v dbus.Variant) {
		t.Helper()
		if err := props.Set(m, iface, name, v); err != nil {
			t.Fatal(err)
		}
		e.purposeAt = 0 // these messages have no serials
	}
	e.FocusIn(other)
	if b.Focused() {
		t.Error("FocusIn of another connection")
	}
	b.engineFocus(e, 1, true)
	for _, v := range []dbus.Variant{dbus.MakeVariant(uint32(8)), dbus.MakeVariant([]any{uint32(8)}), dbus.MakeVariant([]any{"8", "0"}), {}} {
		if set(daemon, engineIface, "ContentType", v); b.Password() {
			t.Errorf("%v made it a password field", v)
		}
	}
	set(daemon, engineIface, "Other", contentType(PurposePassword))
	set(daemon, serviceIface, "ContentType", contentType(PurposePassword))
	set(other, engineIface, "ContentType", contentType(PurposePassword))
	if b.Password() {
		t.Error("another property, interface or sender made it a password field")
	}
	set(daemon, engineIface, "ContentType", contentType(PurposePassword))
	if !b.Password() {
		t.Error("not a password field")
	}
	set(other, engineIface, "ContentType", contentType(0))
	e.FocusOut(other)
	engineService{e}.Destroy(other)
	if !b.Password() {
		t.Error("another connection ended the password field")
	}
	if set(daemon, engineIface, "ContentType", contentType(0)); b.Password() {
		t.Error("still a password field")
	}
}

// While the engine is selected only to see the field, no change is reported; afterwards only what lasts
func TestLook(t *testing.T) {
	passwordHold = 20 * time.Millisecond
	defer func() { passwordHold = 0 }()
	for _, c := range []struct {
		name          string
		before, after bool // password field reported before; purpose seen while looking
		yielded       bool
		want          []bool
	}{
		{"password field, layout selected again", false, true, true, nil},
		{"password field, engine kept", false, true, false, []bool{true}},
		{"known password field, layout selected again", true, true, true, []bool{true, false}},
		{"known password field, engine kept", true, true, false, []bool{true}},
		{"ordinary field", false, false, false, nil},
	} {
		b, e1, e2 := twoEngines()
		var got []bool
		b.WatchPassword(func(p bool) { got = append(got, p) }) // called while pmu is held
		if c.before {
			b.engineFocus(e1, 1, true)
			e1.setPurpose(2, PurposePassword)
		}
		b.BeginLook()
		b.engineFocus(e1, 3, false)
		b.engineFocus(e2, 4, true)
		if c.after {
			e2.setPurpose(5, PurposePassword)
		}
		b.SettlePassword()
		if b.Password() != c.after {
			t.Errorf("%s: seen %v", c.name, b.Password())
		}
		if c.yielded {
			b.engineFocus(e2, 6, false)
		}
		b.EndLook()
		time.Sleep(2 * passwordHold)
		b.pmu.Lock()
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: reported %v", c.name, got)
		}
		b.pmu.Unlock()
	}
}

// A password field that is an ordinary one for a moment, or loses the engine, stays one until it is clear
func TestPasswordHold(t *testing.T) {
	passwordHold = 50 * time.Millisecond
	defer func() { passwordHold = 0 }()
	b, e1, e2 := twoEngines()
	var got []bool
	b.WatchPassword(func(p bool) { got = append(got, p) }) // called while pmu is held
	b.engineFocus(e1, 1, true)
	e1.setPurpose(2, PurposePassword)
	e1.setPurpose(3, 0)
	e1.setPurpose(4, PurposePassword)
	b.SettlePassword()
	time.Sleep(2 * passwordHold)
	b.engineFocus(e1, 5, false)
	b.engineFocus(e2, 6, true)
	e2.setPurpose(7, PurposePassword)
	b.SettlePassword()
	if !b.Password() {
		t.Error("the field is still a password field")
	}
	e2.setPurpose(8, 0)
	if !b.Password() {
		t.Error("ended at once")
	}
	b.SettlePassword()
	if b.Password() {
		t.Error("did not end")
	}
	b.pmu.Lock()
	defer b.pmu.Unlock()
	if !slices.Equal(got, []bool{true, false}) {
		t.Errorf("reported %v", got)
	}
}

// After switching the engine back, WaitFocus also waits for the purpose of the field
func TestWaitFocusPurpose(t *testing.T) {
	b, e, _ := twoEngines()
	go func() {
		b.engineFocus(e, 1, true)
		time.Sleep(20 * time.Millisecond)
		e.setPurpose(2, PurposePassword)
	}()
	if !b.WaitFocus(time.Second) || !b.Password() {
		t.Errorf("focus %v, password %v", b.Focused(), b.Password())
	}
	b, e, _ = twoEngines()
	b.engineFocus(e, 1, true) // and the purpose never comes
	start := time.Now()
	if !b.WaitFocus(5*time.Second) || time.Since(start) > 2*time.Second {
		t.Errorf("focus %v after %v", b.Focused(), time.Since(start))
	}
	b, _, _ = twoEngines()
	if b.WaitFocus(10 * time.Millisecond) {
		t.Error("focus without a FocusIn")
	}
}

// ---- Switcher ----

type fakeAPI struct {
	cur   string
	sets  []string
	fail  bool
	rdErr bool
}

func (f *fakeAPI) GlobalEngine() (string, error) {
	if f.rdErr {
		return "", errors.New("read")
	}
	return f.cur, nil
}

func (f *fakeAPI) SetGlobalEngine(n string) error {
	if f.fail {
		return errors.New("set")
	}
	f.sets = append(f.sets, n)
	f.cur = n
	return nil
}

func newSwitcher(t *testing.T, api *fakeAPI) *Switcher {
	return &Switcher{API: api, State: filepath.Join(t.TempDir(), "state", "y2-remote", "ibus-engine-before"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func readState(t *testing.T, s *Switcher) (string, bool) {
	b, err := os.ReadFile(s.State)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

func TestActivateRestore(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	if api.cur != EngineName {
		t.Fatalf("not switched: %s", api.cur)
	}
	if st, ok := readState(t, s); !ok || st != "anthy\n" {
		t.Fatalf("record: %q %v", st, ok)
	}
	if fi, _ := os.Stat(s.State); fi.Mode().Perm() != 0o600 {
		t.Errorf("record permissions: %v", fi.Mode())
	}
	if err := s.Activate(); err != nil || len(api.sets) != 1 {
		t.Fatalf("double switch: %v %v", err, api.sets)
	}
	if got, err := s.Restore(); err != nil || got != "anthy" {
		t.Fatal(got, err)
	}
	if api.cur != "anthy" {
		t.Fatalf("not restored: %s", api.cur)
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("the record should be removed")
	}
	if _, err := s.Restore(); err != nil || len(api.sets) != 2 {
		t.Fatalf("double restore: %v %v", err, api.sets)
	}
}

func TestRestoreRespectsUserChoice(t *testing.T) {
	api := &fakeAPI{cur: "xkb:jp::jpn"}
	s := newSwitcher(t, api)
	s.Activate()
	api.cur = "anthy" // the user selected an input source while switched
	if got, err := s.Restore(); err != nil || got != "" {
		t.Fatal(err)
	}
	if api.cur != "anthy" || len(api.sets) != 1 {
		t.Fatalf("overwrote the user's choice: %s %v", api.cur, api.sets)
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("the record should be removed")
	}
}

func TestRestoreFailureKeepsState(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	s.Activate()
	api.fail = true
	if _, err := s.Restore(); err == nil {
		t.Fatal("a failure must be an error")
	}
	if st, ok := readState(t, s); !ok || st != "anthy\n" {
		t.Fatal("on failure the record must be kept (restored at the next start)")
	}
}

func TestActivateFailureRemovesState(t *testing.T) {
	api := &fakeAPI{cur: "anthy", fail: true}
	s := newSwitcher(t, api)
	if err := s.Activate(); err == nil {
		t.Fatal("a failure must be an error")
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("if switching fails, no record must remain")
	}
}

func TestReassert(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	if _, err := s.Reassert(); err == nil {
		t.Fatal("must be an error before switching")
	}
	s.Activate()
	if re, err := s.Reassert(); err != nil || re {
		t.Fatalf("does nothing if unchanged: %v %v", re, err)
	}
	api.cur = "xkb:jp::jpn" // GNOME reset the input source, e.g. when unlocking the screen
	if re, err := s.Reassert(); err != nil || !re || api.cur != EngineName {
		t.Fatalf("should switch back: %v %v %s", re, err, api.cur)
	}
	s.Restore()
	if api.cur != "anthy" {
		t.Fatalf("returns to the original (before switching): %s", api.cur)
	}
}

func TestRecover(t *testing.T) {
	cases := []struct {
		name   string
		record string
		cur    string
		want   string
		sets   int
	}{
		{"still our engine", "anthy\n", EngineName, "anthy", 1},
		{"unset", "xkb:jp::jpn\n", "", "xkb:jp::jpn", 1},
		{"user selected another", "anthy\n", "xkb:jp::jpn", "xkb:jp::jpn", 0},
		{"invalid record", EngineName + "\n", EngineName, EngineName, 0},
	}
	for _, c := range cases {
		api := &fakeAPI{cur: c.cur}
		s := newSwitcher(t, api)
		os.MkdirAll(filepath.Dir(s.State), 0o700)
		os.WriteFile(s.State, []byte(c.record), 0o600)
		if err := s.Recover(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if api.cur != c.want || len(api.sets) != c.sets {
			t.Errorf("%s: cur=%s sets=%v", c.name, api.cur, api.sets)
		}
		if _, ok := readState(t, s); ok {
			t.Errorf("%s: the record should be removed", c.name)
		}
	}
	// Without a record, nothing happens
	api := &fakeAPI{cur: "anthy", rdErr: true}
	if err := newSwitcher(t, api).Recover(); err != nil || len(api.sets) != 0 {
		t.Errorf("no record: %v", err)
	}
}

func TestStatePath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/x/state")
	if p, _ := StatePath(); p != "/x/state/y2-remote/ibus-engine-before" {
		t.Error(p)
	}
	t.Setenv("XDG_STATE_HOME", "relative")
	t.Setenv("HOME", "/home/u")
	if p, _ := StatePath(); p != "/home/u/.local/state/y2-remote/ibus-engine-before" {
		t.Error(p)
	}
}

// Set the global engine again if it was unset after closing the registering connection (measured on the desktop
// 2026-12-15)
func TestEnsureEngine(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	api := &fakeAPI{cur: ""}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || api.cur != "xkb:jp::jpn" || len(api.sets) != 1 {
		t.Fatalf("unset: should set it again: %v %s %v", err, api.cur, api.sets)
	}
	api = &fakeAPI{cur: EngineName}
	if err := EnsureEngine(api, "anthy", 3, 0, log); err != nil || api.cur != "anthy" {
		t.Fatalf("still our engine: should set it again: %v %s", err, api.cur)
	}
	api = &fakeAPI{cur: "xkb:jp::jpn"}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || len(api.sets) != 0 {
		t.Fatalf("already back: should do nothing: %v %v", err, api.sets)
	}
	api = &fakeAPI{cur: "mozc-jp"}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || len(api.sets) != 0 {
		t.Fatalf("must not overwrite the user's choice: %v %v", err, api.sets)
	}
	api = &fakeAPI{cur: "", fail: true}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err == nil {
		t.Fatal("must be an error if it cannot be restored")
	}
}
