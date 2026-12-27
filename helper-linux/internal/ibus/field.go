package ibus

import "time"

// Whether a text field has the focus (WatchField). Two things that ibus-daemon and GNOME Shell do stand in the way
// (measured 2026-12-28, IBus 1.5.34, GNOME 50):
//
//   - While no field has the focus, ibus-daemon gives it to an input context of its own, named "fake". The engine gets a
//     FocusIn for that one too. Only FocusInId tells which one it is.
//   - When a password field gets the focus, GNOME Shell selects another engine, and this one is told nothing more. So
//     while another engine is selected the last state counts, until Committer.LookField looks again.

// fakeClient is the name of ibus-daemon's own input context.
const fakeClient = "fake"

// fieldHold is how long no field must have the focus before that is reported: between two fields there is a moment
// without, and GNOME Shell selects another engine only just after the focus left this one.
var fieldHold = 100 * time.Millisecond

// fieldState is guarded by Bus.pmu.
type fieldState struct {
	watch func(bool)  // called with pmu held, so changes are reported in order
	told  bool        // what watch was told last
	on    bool        // a text field has the focus, as far as known
	away  bool        // another engine is selected
	out   *time.Timer // on is about to become false
}

func (f *fieldState) stop() {
	if f.out != nil {
		f.out.Stop()
		f.out = nil
	}
}

// WatchField sets fn to be called whenever a text field gets the focus or none has it any more, and at once if one has it
// (nil stops). It is told nothing about the field.
func (b *Bus) WatchField(fn func(bool)) {
	b.pmu.Lock()
	b.field.stop()
	b.field.watch, b.field.told, b.field.on = fn, false, false
	b.pmu.Unlock()
	b.updateField()
}

func (b *Bus) updateField() {
	b.pmu.Lock() // lock order: pmu, mu
	defer b.pmu.Unlock()
	f := &b.field
	if f.watch == nil {
		return
	}
	b.mu.Lock()
	on := b.focusedLocked() != nil && !b.inFake
	b.mu.Unlock()
	if on {
		f.stop()
		f.on = true
	} else if f.on && !f.away && f.out == nil {
		var t *time.Timer
		t = time.AfterFunc(fieldHold, func() {
			b.pmu.Lock()
			defer b.pmu.Unlock()
			if f.out == t {
				f.out, f.on = nil, false
				b.tellFieldLocked()
			}
		})
		f.out = t
	}
	b.tellFieldLocked()
}

func (b *Bus) tellFieldLocked() {
	f := &b.field
	if f.watch != nil && !b.looking && f.told != f.on {
		f.told = f.on
		f.watch(f.on)
	}
}

// engineSelected handles GlobalEngineChanged.
func (b *Bus) engineSelected(name string) {
	b.pmu.Lock()
	b.field.away = name != b.engine
	if b.field.away {
		b.field.stop()
	}
	b.pmu.Unlock()
	b.updateField()
}

// LookField brings the state that WatchField reports up to date if another engine was selected from outside: it selects
// y2-remote-commit again, and in a password field then the other one, as ToPassword does. To be called a moment after a
// click or a key that can have moved the focus. Like there, nothing is logged.
func (c *Committer) LookField() {
	if time.Now().Before(c.pauseUntil) {
		return
	}
	pb, ok := c.Bus.(PasswordBus)
	if r, reg := c.Bus.(Registered); !ok || reg && !r.Alive() {
		return
	}
	pb.BeginLook()
	defer pb.EndLook()
	if re, err := c.Switcher.Reassert(); err != nil || !re {
		return
	}
	c.Switcher.changedOutside() // neither this nor Yield is to be logged
	c.Bus.WaitFocus(c.FocusWait)
	if !pb.AwaitPassword(fieldWait) {
		return
	}
	pb.SettlePassword()
	if pb.Password() && c.Switcher.Yield() {
		time.Sleep(yieldWait)
	}
}
