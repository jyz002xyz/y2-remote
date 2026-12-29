package ibus

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// fakeDaemon is a fake ibus-daemon. It reproduces the behavior measured on the desktop (closing the registering
// connection unsets a global engine that is not in the registration list).
type fakeDaemon struct {
	global   string
	connects int // number of registering connections created
	dials    int // number of non-registering connections created
	closes   int // number of registering connections closed
	unsets   int // number of times closing unset the global engine
	sets     []string
}

func (d *fakeDaemon) GlobalEngine() (string, error) { return d.global, nil }
func (d *fakeDaemon) SetGlobalEngine(n string) error {
	d.sets = append(d.sets, n)
	d.global = n
	return nil
}

type fakeReg struct {
	d      *fakeDaemon
	closed bool
	dead   bool
}

func (r *fakeReg) GlobalEngine() (string, error)  { return r.d.GlobalEngine() }
func (r *fakeReg) SetGlobalEngine(n string) error { return r.d.SetGlobalEngine(n) }
func (r *fakeReg) WaitFocus(time.Duration) bool   { return true }
func (r *fakeReg) Focused() bool                  { return true }
func (r *fakeReg) Commit(string) error            { return nil }
func (r *fakeReg) Alive() bool                    { return !r.closed && !r.dead }
func (r *fakeReg) Close() error {
	if !r.closed && !r.dead { // closing an already dropped connection does nothing to ibus-daemon
		r.closed = true
		r.d.closes++
		r.d.global = "" // _component_destroy_cb -> check_global_engine -> set_global_engine(NULL)
		r.d.unsets++
	}
	return nil
}

type fakePlain struct{ d *fakeDaemon }

func (p fakePlain) GlobalEngine() (string, error)  { return p.d.GlobalEngine() }
func (p fakePlain) SetGlobalEngine(n string) error { return p.d.SetGlobalEngine(n) }
func (p fakePlain) Close() error                   { return nil }

func newKeeper(d *fakeDaemon, state string) (*Keeper, *[]*fakeReg) {
	var regs []*fakeReg
	k := &Keeper{
		Connect: func(func(string)) (Registered, error) {
			d.connects++
			r := &fakeReg{d: d}
			regs = append(regs, r)
			return r, nil
		},
		Dial:           func() (Plain, error) { d.dials++; return fakePlain{d}, nil },
		State:          state,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnsureTries:    3,
		EnsureInterval: time.Millisecond,
	}
	return k, &regs
}

func statePath(t *testing.T) string {
	return filepath.Join(t.TempDir(), "state", "y2-remote", "ibus-engine-before")
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// Keeping the connection: even if screen sharing starts and stops twice in one run, there is a single registering
// connection that is never closed, the original engine comes back after each stop, and the "unset" path is never
// taken
func TestKeeperStartStopTwice(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	st := statePath(t)
	k, regs := newKeeper(d, st)
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		c, err := k.Start()
		if err != nil || c == nil {
			t.Fatalf("start #%d: %v", i+1, err)
		}
		if d.global != EngineName || !exists(st) {
			t.Fatalf("#%d: not switched %q record=%v", i+1, d.global, exists(st))
		}
		if err := k.Stop(); err != nil {
			t.Fatal(err)
		}
		if d.global != "xkb:jp::jpn" || exists(st) {
			t.Fatalf("#%d: not restored %q record=%v", i+1, d.global, exists(st))
		}
	}
	if d.connects != 1 || d.closes != 0 || d.unsets != 0 || d.dials != 0 {
		t.Fatalf("connects %d, closes %d, unsets %d, non-registering connections %d", d.connects, d.closes, d.unsets, d.dials)
	}
	if (*regs)[0].closed {
		t.Fatal("the registering connection was closed")
	}
	// Exit: closing unsets the engine, but the non-registering connection sets it again
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if d.global != "xkb:jp::jpn" || d.closes != 1 || d.unsets != 1 || d.dials != 1 {
		t.Fatalf("after exit %q closes %d unsets %d non-registering connections %d", d.global, d.closes, d.unsets, d.dials)
	}
	if err := k.Close(); err != nil { // the second call does nothing
		t.Fatal(err)
	}
}

// Exit during screen sharing: restore first, then close, and set it again if it was unset
func TestKeeperCloseWhileActive(t *testing.T) {
	d := &fakeDaemon{global: "anthy"}
	st := statePath(t)
	k, _ := newKeeper(d, st)
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if d.global != "anthy" || exists(st) {
		t.Fatalf("after exit %q record=%v", d.global, exists(st))
	}
}

// Abnormal exit (neither Stop nor Close is called): the connection drops and the engine is unset. Recover at the next
// start restores it from the record
func TestKeeperRecoverAfterCrash(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	st := statePath(t)
	k, regs := newKeeper(d, st)
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	(*regs)[0].Close() // the process died and ibus-daemon closed the connection
	if d.global != "" || !exists(st) {
		t.Fatalf("after abnormal exit %q record=%v", d.global, exists(st))
	}
	k2, _ := newKeeper(d, st)
	if err := k2.Recover(); err != nil {
		t.Fatal(err)
	}
	if d.global != "xkb:jp::jpn" || exists(st) {
		t.Fatalf("after recovery %q record=%v", d.global, exists(st))
	}
}

// If the connection dropped (ibus-daemon restart, etc.), reconnect at the next start
func TestKeeperReconnects(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, regs := newKeeper(d, statePath(t))
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	(*regs)[0].dead = true
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	if d.connects != 2 {
		t.Fatalf("did not reconnect: %d", d.connects)
	}
	if err := k.Stop(); err != nil || d.global != "xkb:jp::jpn" {
		t.Fatalf("%v %q", err, d.global)
	}
}

// watchedReg is a connection that reports the focus of text fields.
type watchedReg struct {
	*fakeReg
	fn func(bool)
}

func (r *watchedReg) WatchField(fn func(bool)) { r.fn = fn }

// WatchField goes on with the next connection; until then, no field has the focus
func TestKeeperWatchField(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	var regs []*watchedReg
	k.Connect = func(func(string)) (Registered, error) {
		r := &watchedReg{fakeReg: &fakeReg{d: d}}
		regs = append(regs, r)
		return r, nil
	}
	var got []bool
	k.WatchField(func(on bool) { got = append(got, on) }) // not connected yet
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	regs[0].fn(true)
	regs[0].dead = true
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	regs[1].fn(true)
	if !slices.Equal(got, []bool{true, false, true}) {
		t.Errorf("told %v", got)
	}
	k.WatchField(nil)
	if regs[1].fn != nil {
		t.Error("not stopped")
	}
}

// After a restart of ibus-daemon during screen sharing the next text connects again, and the input source from before
// still comes back at the end. Until that works, text is handled as for a password field
func TestReconnectWhileActive(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	st := statePath(t)
	k, regs := newKeeper(d, st)
	cm, err := k.Start()
	if err != nil {
		t.Fatal(err)
	}
	(*regs)[0].dead = true
	d.global = ""
	connect := k.Connect
	k.Connect = func(func(string)) (Registered, error) { d.connects++; return nil, errors.New("not running yet") }
	for range 3 {
		if !cm.ToPassword(time.Time{}) {
			t.Error("handled as for an ordinary field")
		}
	}
	if d.connects != 2 {
		t.Errorf("%d connections, want one more", d.connects)
	}
	k.Connect, cm.pauseUntil = connect, time.Time{}
	for range 2 { // the field is not known right after connecting
		if !cm.ToPassword(time.Time{}) || d.global != EngineName {
			t.Error("handled as for an ordinary field")
		}
	}
	cm.pauseUntil = time.Time{}
	if cm.ToPassword(time.Time{}) || d.global != EngineName || cm.CommitText("a") != nil {
		t.Errorf("not connected again, engine %q", d.global)
	}
	if err := k.Stop(); err != nil || d.global != "xkb:jp::jpn" || exists(st) {
		t.Errorf("%v, engine %q, record %v", err, d.global, exists(st))
	}
	if cm.Bus.(*fakeReg).dead = true; !cm.ToPassword(time.Time{}) || d.connects != 3 {
		t.Errorf("connected again after the end")
	}
}

// The end of screen sharing while ibus-daemon is gone
func TestStopWithoutConnection(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, regs := newKeeper(d, statePath(t))
	cm, err := k.Start()
	if err != nil {
		t.Fatal(err)
	}
	(*regs)[0].dead = true
	k.Connect = func(func(string)) (Registered, error) { return nil, errors.New("gone") }
	cm.ToPassword(time.Time{})
	if err := k.Stop(); err != nil {
		t.Error(err)
	}
}

// If the user selected another input source during screen sharing, keep that choice at stop and after exit
func TestKeeperRespectsUserChoice(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	d.global = "anthy"
	if err := k.Stop(); err != nil || d.global != "anthy" {
		t.Fatalf("%v %q", err, d.global)
	}
	if err := k.Close(); err != nil || d.global != "anthy" {
		t.Fatalf("%v %q", err, d.global)
	}
}

// fakeFields is a connection whose field is a password field, as long as our engine is selected
type fakeFields struct {
	*fakeReg
	password bool
	lost     int // password fields that turn out to be gone while settling
	settled  int
	looks    []string
}

func (r *fakeFields) BeginLook() { r.looks = append(r.looks, "begin") }
func (r *fakeFields) EndLook()   { r.looks = append(r.looks, "end") }

func (r *fakeFields) Password() bool                   { return r.password && r.d.global == EngineName }
func (r *fakeFields) WatchPassword(func(bool))         {}
func (r *fakeFields) AwaitPassword(time.Duration) bool { return r.Password() }
func (r *fakeFields) SettlePassword() {
	r.settled++
	if r.settled <= r.lost {
		r.d.global = "xkb:us::eng" // GNOME Shell selected the layout again
	}
}

// ToPassword looks with our engine, and leaves the layout that GNOME Shell selected for typing the keys
func TestToPassword(t *testing.T) {
	for _, c := range []struct {
		name     string
		global   string // "" for our engine
		password bool
		lost     int
		want     bool
		after    string
		reverted int
	}{
		{"ordinary field", "", false, 0, false, EngineName, 0},
		{"ordinary field, input source switched", "anthy", false, 0, false, EngineName, 1},
		{"password field, our engine", "", true, 0, true, EngineName, 0},
		{"password field in GNOME Shell", "xkb:us::eng", true, 0, true, "xkb:us::eng", 0},
		{"password field, switched again meanwhile", "xkb:us::eng", true, 1, true, "xkb:us::eng", 0},
		{"password field, another input method", "anthy", true, 0, true, EngineName, 0},
		{"password field, switched again every time", "xkb:us::eng", true, 9, true, "xkb:us::eng", 0},
	} {
		d := &fakeDaemon{global: "xkb:jp::jpn"}
		k, _ := newKeeper(d, statePath(t))
		r := &fakeFields{fakeReg: &fakeReg{d: d}, password: c.password, lost: c.lost}
		k.Connect = func(func(string)) (Registered, error) { return r, nil }
		cm, err := k.Start()
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		cm.OnReassert = func() { n++ }
		if c.global != "" {
			d.global = c.global
		}
		if got := cm.ToPassword(time.Time{}); got != c.want || d.global != c.after || n != c.reverted {
			t.Errorf("%s: %v, engine %q, reported %d times", c.name, got, d.global, n)
		}
		if !slices.Equal(r.looks, []string{"begin", "end"}) {
			t.Errorf("%s: looks %v", c.name, r.looks)
		}
		k.Stop()
	}
}

// appBus is a Bus whose field belongs to an application that says late, or not steadily, what the field is for.
type appBus struct {
	engine   string
	b        *Bus
	e        *Engine
	serial   uint32
	purposes []purposeAt // after our engine is selected
	err      error       // of GlobalEngine
	asked    int
	fake     bool // no field has the focus
}

type purposeAt struct {
	after   time.Duration // the one before
	purpose uint32
}

func (a *appBus) GlobalEngine() (string, error) {
	a.asked++
	return a.engine, a.err
}

func (a *appBus) SetGlobalEngine(name string) error {
	a.engine = name
	a.serial += 10
	client := "gnome-shell"
	if a.fake {
		client = fakeClient
	}
	if name == EngineName { // ibus-daemon makes a new engine, which does not know the purpose yet
		a.e.mu.Lock()
		a.e.purpose, a.e.purposeAt = 0, 0
		a.e.mu.Unlock()
	}
	a.b.engineFocusOf(a.e, a.serial, name == EngineName, client)
	if name == EngineName {
		go a.say(a.serial)
	}
	return nil
}

func (a *appBus) say(serial uint32) {
	for _, p := range a.purposes {
		time.Sleep(p.after)
		serial++
		a.e.setPurpose(serial, p.purpose)
	}
}

// What the field is for can arrive after the text, and change for a moment with every character: "no password field"
// counts only if it lasts
func TestToPasswordAppIsLate(t *testing.T) {
	passwordHold = 150 * time.Millisecond
	defer func() { passwordHold = 0 }()
	const ms = time.Millisecond
	steady := []purposeAt{{0, PurposePassword}}
	for _, c := range []struct {
		name     string
		layout   bool // GNOME Shell selected a layout
		clicked  bool
		purposes []purposeAt
		want     bool
	}{
		{"password field", true, false, steady, true},
		{"seen while it is an ordinary one for a moment", true, false, []purposeAt{{0, 0}, {5 * ms, PurposePassword}}, true},
		{"ordinary for a moment after being seen", true, false,
			[]purposeAt{{0, PurposePassword}, {2 * ms, 0}, {5 * ms, PurposePassword}}, true},
		{"late after switching back", true, false, []purposeAt{{0, 0}, {80 * ms, PurposePassword}}, true},
		{"ordinary field", true, false, []purposeAt{{0, 0}}, false},
		{"just clicked, late", false, true, []purposeAt{{60 * ms, PurposePassword}}, true},
		{"just clicked, ordinary field", false, true, []purposeAt{{0, 0}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b, e, _ := twoEngines()
			a := &appBus{b: b, e: e, engine: EngineName, purposes: c.purposes}
			cm := &Committer{Bus: b, FocusWait: 300 * ms, Switcher: &Switcher{API: a, Log: slog.New(slog.DiscardHandler), on: true}}
			moved := time.Time{}
			if c.layout {
				a.engine = "xkb:us::eng"
			} else {
				b.engineFocus(e, 1, true)
				e.setPurpose(2, 0)
				go a.say(2)
			}
			if c.clicked {
				moved = time.Now()
			}
			a.serial = 100
			if got := cm.ToPassword(moved); got != c.want {
				t.Errorf("%v", got)
			}
		})
	}
}

// Without an answer of ibus-daemon the text is handled as for a password field. If it was waited for, it is not asked
// again with the next text
func TestToPasswordNoAnswer(t *testing.T) {
	for _, c := range []struct {
		err  error
		asks int
	}{{context.DeadlineExceeded, 1}, {dbus.ErrClosed, 3}} {
		b, e, _ := twoEngines()
		a := &appBus{b: b, e: e, err: c.err}
		cm := &Committer{Bus: b, Switcher: &Switcher{API: a, Log: slog.New(slog.DiscardHandler), on: true}}
		for range 3 {
			if !cm.ToPassword(time.Time{}) {
				t.Errorf("%v: handled as for an ordinary field", c.err)
			}
		}
		if a.asked != c.asks {
			t.Errorf("%v: asked %d times", c.err, a.asked)
		}
	}
}

// silentBus is an ibus-daemon that accepts connections and never answers.
func silentBus(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return "unix:path=" + path
}

// Calls of an ibus-daemon that does not answer end
func TestTimeLimits(t *testing.T) {
	connectWait, callWait = 50*time.Millisecond, 50*time.Millisecond
	defer func() { connectWait, callWait = 10*time.Second, 2*time.Second }()
	start := time.Now()
	addr := silentBus(t)
	if _, err := Connect(addr, nil); err == nil {
		t.Error("connected")
	}
	if _, err := Dial(addr); err == nil {
		t.Error("connected")
	}
	here, there := net.Pipe()
	go io.Copy(io.Discard, there)
	conn, err := dbus.NewConn(here)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	b := &Bus{conn: conn}
	if _, err := b.GlobalEngine(); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("GlobalEngine: %v", err)
	}
	if err := b.SetGlobalEngine(EngineName); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("SetGlobalEngine: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
}

// Nothing is logged with the texts for a password field, however many there are. That the input source changed is logged
// once, and again after y2-remote-commit was selected for an ordinary field
func TestToPasswordLogsNothing(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	var logs bytes.Buffer
	k.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r := &fakeFields{fakeReg: &fakeReg{d: d}, password: true}
	k.Connect = func(func(string)) (Registered, error) { return r, nil }
	cm, err := k.Start()
	if err != nil {
		t.Fatal(err)
	}
	lines := func() int { defer logs.Reset(); return strings.Count(logs.String(), "\n") }
	selectLayout := func() { d.global = "xkb:us::eng"; k.onChanged(d.global) } // GNOME Shell, and the signal
	lines()
	selectLayout()
	if !strings.Contains(logs.String(), "level=DEBUG") { // it tells when a password field got the focus
		t.Errorf("logged as usual: %s", logs.String())
	}
	if n := lines(); n != 1 {
		t.Fatalf("%d lines for the first change", n)
	}
	for range 3 {
		if !cm.ToPassword(time.Time{}) {
			t.Fatal("not recognized")
		}
		k.onChanged(d.global) // of Yield
		selectLayout()
	}
	if n := lines(); n != 0 {
		t.Fatalf("%d lines in a password field", n)
	}
	r.password = false
	if cm.ToPassword(time.Time{}) || lines() != 1 {
		t.Fatal("an ordinary field: one line for switching back expected")
	}
	selectLayout()
	if n := lines(); n != 1 {
		t.Fatalf("%d lines for the next change", n)
	}
	// Without a line before: Yield is not logged either
	r.password = true
	cm.CommitText("a") // logs that it switched back
	lines()
	d.global = "xkb:us::eng" // the signal is late
	cm.ToPassword(time.Time{})
	k.onChanged(d.global)
	if n := lines(); n != 0 {
		t.Fatalf("%d lines for a late signal", n)
	}
}

// OnReassert is called only when a global engine changed from outside is switched back before committed text (added
// 2026-12-19)
func TestCommitterOnReassert(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	c, err := k.Start()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	c.OnReassert = func() { n++ }
	if err := c.CommitText("a"); err != nil || n != 0 {
		t.Fatalf("not called if unchanged: err=%v n=%d", err, n)
	}
	d.global = "anthy" // input source switched (Super+Space, etc.)
	if err := c.CommitText("i"); err != nil || n != 1 || d.global != EngineName {
		t.Fatalf("called once when switched back: err=%v n=%d global=%q", err, n, d.global)
	}
	if err := c.CommitText("u"); err != nil || n != 1 {
		t.Fatalf("not called after switching back: err=%v n=%d", err, n)
	}
	k.Stop()
}
