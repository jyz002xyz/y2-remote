package scene

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type fakeSource struct {
	mu    sync.Mutex
	read  Lock // what Read returns
	reads int
	fn    func(Lock)
}

func (f *fakeSource) Read(context.Context) Lock {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.read
}
func (f *fakeSource) Watch(fn func(Lock)) { f.fn = fn }
func (f *fakeSource) Close()              {}

func TestDecide(t *testing.T) {
	for _, c := range []struct {
		l    Lock
		pw   bool
		want string
	}{
		{Unlocked, false, ipc.SceneNormal}, {Unlocked, true, ipc.ScenePassword}, {Locked, false, ipc.SceneLocked},
		{Locked, true, ipc.SceneLocked}, {LockUnknown, false, ipc.SceneUnknown}, {LockUnknown, true, ipc.ScenePassword},
	} {
		if got := Decide(c.l, c.pw); got != c.want {
			t.Errorf("Decide(%v, %v) = %s, want %s", c.l, c.pw, got, c.want)
		}
	}
	if !Secure(ipc.SceneLocked) || !Secure(ipc.ScenePassword) || Secure(ipc.SceneNormal) || Secure(ipc.SceneUnknown) {
		t.Fatal("Secure")
	}
}

// Only graphical logind sessions are used for LockedHint (an SSH tty session says nothing about the desktop)
func TestGraphicalType(t *testing.T) {
	for v, want := range map[any]bool{"wayland": true, "x11": true, "tty": false, "unspecified": false, "": false, 1: false} {
		if got := GraphicalType(v); got != want {
			t.Errorf("GraphicalType(%v) = %v, want %v", v, got, want)
		}
	}
}

func TestCombine(t *testing.T) {
	no, un, lo := part{}, part{known: true}, part{known: true, locked: true}
	for _, c := range []struct {
		ss, ld part
		want   Lock
	}{
		{no, no, LockUnknown}, {un, no, Unlocked}, {no, un, Unlocked}, {lo, un, Locked}, {un, lo, Locked},
		{no, lo, Locked}, {lo, no, Locked}, {un, un, Unlocked},
	} {
		if got := Combine(c.ss, c.ld); got != c.want {
			t.Errorf("Combine(%v, %v) = %v, want %v", c.ss, c.ld, got, c.want)
		}
	}
}

func TestTrackerReportsChangesInOrder(t *testing.T) {
	src := &fakeSource{read: Unlocked}
	var got []string
	tr := NewTracker(src, false, func(s string) { got = append(got, s) })
	if s, _ := tr.Scene(); s != ipc.SceneNormal {
		t.Fatal(s)
	}
	_, p1 := tr.Scene()
	tr.SetPassword(true)
	src.fn(Locked)
	src.fn(Locked) // no change
	src.fn(Unlocked)
	tr.SetPassword(false)
	src.fn(LockUnknown)
	want := []string{ipc.SceneNormal, ipc.ScenePassword, ipc.SceneLocked, ipc.ScenePassword, ipc.SceneNormal, ipc.SceneUnknown}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if _, p2 := tr.Scene(); p2 != p1+5 {
		t.Fatalf("periods %d -> %d", p1, p2)
	}
	tr.Close()
	tr.SetPassword(true)
	if len(got) != len(want) {
		t.Fatal("reported after Close")
	}
}

// Committed text re-reads the lock state when the cached scene is normal: a lock that happened just before the text
// (signal not yet received) is honoured
func TestSceneForTextRereadsLock(t *testing.T) {
	src := &fakeSource{read: Unlocked}
	var got []string
	tr := NewTracker(src, false, func(s string) { got = append(got, s) })
	src.read = Locked
	if s, _ := tr.SceneForText(); s != ipc.SceneLocked {
		t.Fatalf("scene %s", s)
	}
	if !slices.Equal(got, []string{ipc.SceneNormal, ipc.SceneLocked}) {
		t.Fatalf("reported %v", got)
	}
	// Not re-read when already secure
	n := src.reads
	tr.SceneForText()
	if src.reads != n {
		t.Fatal("re-read in a secure scene")
	}
	// A failed re-read does not turn a known state into unknown
	src.fn(Unlocked)
	src.read = LockUnknown
	if s, _ := tr.SceneForText(); s != ipc.SceneNormal {
		t.Fatalf("scene %s", s)
	}
}
