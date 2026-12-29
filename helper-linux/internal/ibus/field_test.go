package ibus

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/godbus/dbus/v5"
)

// fieldRig records what WatchField reports.
type fieldRig struct {
	t   *testing.T
	b   *Bus
	got []bool
}

func newFieldRig(t *testing.T) (*fieldRig, *Engine, *Engine) {
	b, e1, e2 := twoEngines()
	b.engine = EngineName
	return &fieldRig{t: t, b: b}, e1, e2
}

func (r *fieldRig) watch(on bool) { r.got = append(r.got, on) }

// want compares what was reported since the last call, once nothing is pending any more.
func (r *fieldRig) want(step string, w ...bool) {
	r.t.Helper()
	time.Sleep(2 * fieldHold)
	synctest.Wait()
	if !slices.Equal(r.got, w) {
		r.t.Fatalf("%s: got %v want %v", step, r.got, w)
	}
	r.got = nil
}

// WatchField is told about the focus of text fields: at once if one has it, at every change that lasts, not while looking
// for a password field, and nothing after it was stopped
func TestWatchField(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, e1, e2 := newFieldRig(t)
		b := r.b
		b.WatchField(r.watch)
		r.want("no field yet")
		b.engineFocus(e1, 1, true)
		r.want("into a field", true)
		b.engineFocus(e1, 2, false)
		time.Sleep(fieldHold / 2)
		b.engineFocus(e2, 3, true)
		r.want("to the next field")
		b.engineFocus(e2, 4, false)
		r.want("out of it", false)
		b.BeginLook()
		b.engineFocus(e1, 5, true)
		b.engineFocus(e1, 6, false)
		time.Sleep(2 * fieldHold)
		b.EndLook()
		r.want("only while looking")
		b.BeginLook()
		b.engineFocus(e1, 7, true)
		r.want("still looking")
		b.EndLook()
		r.want("after looking", true)
		b.engineFocus(e1, 8, false)
		b.WatchField(nil)
		r.want("stopped")
		b.engineFocus(e1, 9, true)
		b.WatchField(r.watch)
		r.want("one has it already", true)
	})
}

// ibus-daemon gives the focus to an input context of its own while no text field has it
func TestWatchFieldFakeContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, e, _ := newFieldRig(t)
		call := func(sender string, serial uint32) dbus.Message {
			return dbus.Message{Headers: map[dbus.HeaderField]dbus.Variant{dbus.FieldSender: dbus.MakeVariant(sender)}}
		}
		// These messages have no serials (0), which count as the newest only the first time
		focus := func(sender, client string) {
			r.b.inAt, e.outAt = 0, 0
			if err := e.FocusInId(call(sender, 0), "/org/freedesktop/IBus/InputContext_1", client); err != nil {
				t.Fatal(err)
			}
		}
		const daemon = "org.freedesktop.DBus"
		r.b.WatchField(r.watch)
		focus(daemon, "fake")
		r.want("no text field")
		if !r.b.Focused() {
			t.Error("committed text is delivered as before")
		}
		focus(daemon, "gnome-shell")
		r.want("a text field", true)
		focus(":1.5", "fake")
		r.want("said by another connection")
		focus(daemon, "fake")
		r.want("out of it", false)
	})
}

// While GNOME Shell has another engine selected, the last state stays. LookField finds the focus then, without a trace in
// the log, and gives a password field its keyboard layout back
func TestLookField(t *testing.T) {
	passwordHold = 150 * time.Millisecond
	defer func() { passwordHold = 0 }()
	synctest.Test(t, func(t *testing.T) {
		r, e, _ := newFieldRig(t)
		var logs bytes.Buffer
		a := &appBus{b: r.b, e: e, engine: EngineName, serial: 100}
		reverted := 0
		cm := &Committer{Bus: passBus{r.b}, FocusWait: 300 * time.Millisecond, OnReassert: func() { reverted++ },
			Switcher: &Switcher{API: signaling{a}, Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), on: true}}
		shell := func(name string) { // GNOME Shell selects an engine
			a.engine = name
			a.serial++
			r.b.engineFocus(e, a.serial, name == EngineName)
			r.b.engineSelected(name)
		}
		r.b.WatchField(r.watch)
		a.serial++
		r.b.engineFocus(e, a.serial, true)
		a.serial++
		e.setPurpose(a.serial, PurposePassword)
		shell("xkb:us::eng")
		r.want("into a password field", true)

		time.Sleep(passwordHold)
		r.b.WatchPassword(func(on bool) { t.Errorf("password field %v reported for looking", on) })
		a.purposes = []purposeAt{{20 * time.Millisecond, PurposePassword}}
		cm.LookField()
		r.want("still there")
		if a.engine != "xkb:us::eng" {
			t.Errorf("engine %q in a password field", a.engine)
		}

		a.purposes, a.fake = []purposeAt{{0, 0}}, true
		cm.LookField()
		r.want("left", false)
		if a.engine != EngineName {
			t.Errorf("engine %q outside", a.engine)
		}
		asked := a.serial
		cm.LookField()
		if a.serial != asked {
			t.Error("selected its own engine again")
		}

		shell("xkb:us::eng")
		r.want("another engine without a field")
		a.fake = false
		cm.LookField()
		r.want("into an ordinary field", true)
		if logs.Len() != 0 || reverted != 0 {
			t.Errorf("reported %d times, logged:\n%s", reverted, &logs)
		}

		// Out of a password field, GNOME Shell selects the user's input method: the log does not tell when
		shell("xkb:us::eng")
		time.Sleep(passwordHold)
		a.purposes, a.fake = []purposeAt{{20 * time.Millisecond, PurposePassword}}, false
		cm.LookField()
		if a.engine != "xkb:us::eng" {
			t.Errorf("engine %q in the second password field", a.engine)
		}
		a.purposes, a.fake = []purposeAt{{0, 0}}, true
		shell("mozc-jp")
		cm.LookField()
		if a.engine != EngineName || logs.Len() != 0 || reverted != 0 {
			t.Errorf("out of a password field: engine %q, reported %d times, logged:\n%s", a.engine, reverted, &logs)
		}

		// An input method may have been chosen at the host: that is said, as before committed text
		shell("mozc-jp")
		cm.LookField()
		if a.engine != EngineName || reverted != 1 || strings.Count(logs.String(), "mozc-jp") != 1 {
			t.Errorf("engine %q, reported %d times, logged:\n%s", a.engine, reverted, &logs)
		}

		// ibus-daemon does not answer: the next clicks do not wait for it
		a.err = context.DeadlineExceeded
		cm.LookField()
		asked2 := a.asked
		if cm.LookField(); a.asked != asked2 {
			t.Error("asked again at once")
		}
		a.err = nil
		time.Sleep(noAnswerPause + time.Second)
		if cm.LookField(); a.asked == asked2 {
			t.Error("not asked any more")
		}
	})
}

// passBus is a Bus without the D-Bus connection that Registered needs.
type passBus struct{ b *Bus }

func (p passBus) WaitFocus(d time.Duration) bool     { return p.b.WaitFocus(d) }
func (p passBus) Focused() bool                      { return p.b.Focused() }
func (p passBus) Commit(string) error                { return nil }
func (p passBus) Password() bool                     { return p.b.Password() }
func (p passBus) AwaitPassword(d time.Duration) bool { return p.b.AwaitPassword(d) }
func (p passBus) SettlePassword()                    { p.b.SettlePassword() }
func (p passBus) WatchPassword(fn func(bool))        { p.b.WatchPassword(fn) }
func (p passBus) BeginLook()                         { p.b.BeginLook() }
func (p passBus) EndLook()                           { p.b.EndLook() }

// signaling adds the signal GlobalEngineChanged, which comes after the focus.
type signaling struct{ *appBus }

func (s signaling) SetGlobalEngine(name string) error {
	err := s.appBus.SetGlobalEngine(name)
	s.b.engineSelected(name)
	return err
}
