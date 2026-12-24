package scene

import (
	"context"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type onlyFrom string

func (o onlyFrom) Sent(sender string) bool { return sender == string(o) }

// Only signals of the service count
func TestSignalSender(t *testing.T) {
	d := &DBusLock{ss: part{known: true, locked: true}, last: Locked}
	ch := make(chan *dbus.Signal, 4)
	ch <- &dbus.Signal{Sender: ":1.66", Path: ssPath, Name: ssIface + ".ActiveChanged", Body: []any{false}}
	close(ch)
	d.loop(ch, onlyFrom(":1.5"))
	if !d.ss.locked {
		t.Fatal("a signal of another program unlocked the scene")
	}
	ch = make(chan *dbus.Signal, 4)
	ch <- &dbus.Signal{Sender: ":1.5", Path: ssPath, Name: ssIface + ".ActiveChanged", Body: []any{false}}
	close(ch)
	d.loop(ch, onlyFrom(":1.5"))
	if d.ss.locked || d.last != Unlocked {
		t.Fatal("the signal of the service did not count")
	}
}

// A signal received during a read is newer than the read, and a failed read keeps what is known
func TestReadMerge(t *testing.T) {
	unlocked := part{known: true}
	d := &DBusLock{ss: unlocked, ld: unlocked, last: Unlocked}
	gen := d.gen
	d.set(func() { d.ss = part{known: true, locked: true} }) // locked during the read
	if l := d.merge(gen, unlocked, unlocked); l != Locked {
		t.Fatalf("an overtaken read gave %v", l)
	}
	if l := d.merge(d.gen, part{}, part{}); l != Locked {
		t.Fatalf("a failed read gave %v", l)
	}
	if l := d.merge(d.gen, unlocked, part{}); l != Unlocked {
		t.Fatalf("a good read gave %v", l)
	}
	// A change between Read and Watch is reported
	got := LockUnknown
	d.set(func() { d.ld = part{known: true, locked: true} })
	d.Watch(func(l Lock) { got = l })
	if got != Locked {
		t.Fatalf("Watch reported %v", got)
	}
}

type overtaken struct {
	fakeSource
	during func()
}

func (o *overtaken) Read(ctx context.Context) Lock {
	l := o.fakeSource.Read(ctx)
	if o.during != nil {
		o.during()
	}
	return l
}

func TestSceneForTextOvertaken(t *testing.T) {
	src := &overtaken{fakeSource: fakeSource{read: Unlocked}}
	tr := NewTracker(src, false, func(string) {})
	src.during = func() { src.fn(Locked) }
	if s, _ := tr.SceneForText(); s != ipc.SceneLocked {
		t.Fatalf("scene %s although it was locked during the read", s)
	}
}
