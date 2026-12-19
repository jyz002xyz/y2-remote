package ibus

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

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

func TestEngineKeysPassThroughAndFocus(t *testing.T) {
	b := &Bus{engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}
	e1 := &Engine{path: "/e/1", b: b}
	e2 := &Engine{path: "/e/2", b: b}
	if handled, _ := e1.ProcessKeyEvent(0x61, 30, 0); handled {
		t.Error("keys must not be processed (passed through)")
	}
	if b.Focused() {
		t.Fatal("no focus initially")
	}
	e1.FocusIn()
	if !b.Focused() || b.focused != e1 {
		t.Fatal("e1 after FocusIn")
	}
	e2.FocusIn()
	e1.FocusOut() // FocusOut of an older engine does not clear e2's focus
	if b.focused != e2 {
		t.Fatal("e2's focus should remain")
	}
	e2.FocusOut()
	if b.Focused() {
		t.Fatal("no focus after FocusOut")
	}
	b.engines[e2.path] = e2
	b.latest = e2
	e2.FocusInId("/ic/1", "gnome-shell")
	b.engines[e2.path] = e2
	if v, _ := (engineProps{}).Get(engineIface, "FocusId"); v.Value() != false {
		t.Error("FocusId must be false")
	}
}

// The password state follows the focused engine's content type purpose (8 password, 9 PIN)
func TestPasswordPurpose(t *testing.T) {
	b := &Bus{engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}
	var got []bool
	b.WatchPassword(func(p bool) { got = append(got, p) })
	e1 := &Engine{path: "/e/1", b: b}
	e2 := &Engine{path: "/e/2", b: b}
	e1.SetContentType(PurposePassword, 0) // not focused yet
	if b.Password() {
		t.Fatal("password without focus")
	}
	e1.FocusIn()
	e1.SetContentType(0, 0) // free form
	e1.SetContentType(PurposePIN, 0)
	e2.FocusIn() // another field (free form) gets the focus
	e2.SetContentType(PurposePassword, 0)
	e2.FocusOut()
	want := []bool{true, false, true, false, true, false}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	// Destroying the focused engine ends the password state
	e1.FocusIn()
	e1.SetContentType(PurposePassword, 0)
	b.mu.Lock()
	b.engines[e1.path] = e1
	b.mu.Unlock()
	if !b.Password() {
		t.Fatal("password expected")
	}
	b.mu.Lock()
	delete(b.engines, e1.path)
	b.focused = nil
	b.mu.Unlock()
	b.updatePassword()
	if b.Password() {
		t.Fatal("password after the engine went away")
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
