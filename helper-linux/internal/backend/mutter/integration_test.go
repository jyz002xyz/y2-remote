package mutter

import (
	"context"
	"io"
	"log/slog"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
)

// TestMutterClipboardRoundTrip runs against a real GNOME session (opt-in: Y2_MUTTER_INTEGRATION=1, with
// DBUS_SESSION_BUS_ADDRESS pointing at that session's bus). Two RemoteDesktop sessions (each with a small virtual
// monitor) hand the clipboard to each other. It decides only from the marker type: it never reads content that
// y2-remote did not write (the session's earlier clipboard content is not read), and it cleans up by the D12 rule
// (the last writer clears the clipboard if it is still the owner).
func TestMutterClipboardRoundTrip(t *testing.T) {
	if os.Getenv("Y2_MUTTER_INTEGRATION") != "1" {
		t.Skip("set Y2_MUTTER_INTEGRATION=1 to run against a real GNOME session")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	o := &Opener{Capture: CaptureVirtual, VirtualWidth: 640, VirtualHeight: 360, VirtualRefresh: 30, Log: log}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	open := func(name string) backend.Session {
		s, err := o.Open(ctx)
		if err != nil {
			t.Fatalf("open session %s: %v", name, err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if !s.ClipboardEnabled() {
			t.Fatalf("session %s: clipboard not enabled", name)
		}
		return s
	}
	a, b := open("a"), open("b")

	type change struct {
		own   bool
		mimes []string
	}
	watch := func(s backend.Session) chan change {
		ch := make(chan change, 16)
		s.WatchClipboard(func(own bool, mimes []string) { ch <- change{own, slices.Clone(mimes)} })
		return ch
	}
	ca, cb := watch(a), watch(b)
	// waitMarker waits until the watcher sees another owner offering the marker type (other changes, such as the
	// session's earlier owner, are skipped without reading anything)
	waitMarker := func(name string, ch chan change) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case c := <-ch:
				marker := slices.Contains(c.mimes, backend.MarkerMIME)
				// only flags and the number of types are logged (never the types or content of other owners)
				t.Logf("session %s: owner changed own=%v types=%d marker=%v", name, c.own, len(c.mimes), marker)
				if !c.own && marker {
					return
				}
			case <-deadline:
				t.Fatalf("session %s did not see the marker type offered by the other session", name)
			}
		}
	}
	readMarker := func(name string, s backend.Session) {
		t.Helper()
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		defer rcancel()
		v, err := s.ReadClipboard(rctx, backend.MarkerMIME, 16)
		if err != nil {
			t.Fatalf("session %s: read the marker type: %v", name, err)
		}
		if string(v) != "1" {
			t.Fatalf("session %s: marker content %q, want \"1\"", name, v)
		}
	}
	content := backend.ClipContent{Types: map[string][]byte{"text/plain;charset=utf-8": []byte("y2-remote integration test")}, Shared: true}

	// a -> b
	if _, err := a.SetClipboard(content); err != nil {
		t.Fatalf("a: set clipboard: %v", err)
	}
	waitMarker("b", cb)
	readMarker("b", b)
	if _, ok := a.OwnedClipboard(); !ok {
		t.Fatal("a: should still own the clipboard")
	}

	// b -> a
	if _, err := b.SetClipboard(content); err != nil {
		t.Fatalf("b: set clipboard: %v", err)
	}
	waitMarker("a", ca)
	readMarker("a", a)
	if _, ok := a.OwnedClipboard(); ok {
		t.Fatal("a: should no longer own the clipboard after b wrote")
	}

	// D12: a is not the owner, so it must not clear; b is, so it clears
	if cleared, err := a.ClearClipboard(time.Second, true); err != nil || cleared {
		t.Fatalf("a: clear while not the owner: cleared=%v err=%v (want false, nil)", cleared, err)
	}
	if cleared, err := b.ClearClipboard(2*time.Second, true); err != nil || !cleared {
		t.Fatalf("b: clear while the owner: cleared=%v err=%v (want true, nil)", cleared, err)
	}
}
