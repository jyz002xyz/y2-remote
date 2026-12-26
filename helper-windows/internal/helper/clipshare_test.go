package helper

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/desktop"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/input"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// fakeShare is a host clipboard in memory for clipboard sharing.
type fakeShare struct {
	mu      sync.Mutex
	set     []clipshare.Content
	foreign map[string][]byte
	fn      func(own bool, mimes []string)
	watches int // Watch calls with a function
	stops   int // Watch(nil) calls
}

func (f *fakeShare) ClipboardEnabled() bool { return true }
func (f *fakeShare) SetClipboard(c clipshare.Content) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.set = append(f.set, c)
	return nil
}
func (f *fakeShare) ReadClipboard(_ context.Context, mime string, limit int64) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.foreign[mime]
	if !ok {
		return nil, clipshare.ErrTooLarge // not reached in these tests
	}
	if int64(len(b)) > limit {
		return nil, clipshare.ErrTooLarge
	}
	return slices.Clone(b), nil
}
func (f *fakeShare) Watch(fn func(own bool, mimes []string)) {
	f.mu.Lock()
	f.fn = fn
	if fn == nil {
		f.stops++
	} else {
		f.watches++
	}
	f.mu.Unlock()
}

// copyOnHost simulates another program copying text on the host.
func (f *fakeShare) copyOnHost(text string) {
	f.mu.Lock()
	f.foreign = map[string][]byte{"text/plain;charset=utf-8": []byte(text)}
	fn := f.fn
	f.mu.Unlock()
	if fn != nil {
		fn(false, []string{"text/plain;charset=utf-8"})
	}
}

func clipPolicy() *ipc.ClipPolicy {
	return &ipc.ClipPolicy{ToHost: []string{"text", "image"}, ToClient: []string{"text", "image"},
		MaxText: 1 << 20, MaxImage: 32 << 20, MaxFile: 256 << 20, MaxFiles: 20, MaxTotal: 1 << 30, Rate: 8 << 20}
}

// expectClip waits for a CLIP_CONTROL of kind (other messages are skipped).
func (r *rig) expectClip(kind string) *ipc.ClipControl {
	r.t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case m, ok := <-r.msgs:
			if !ok {
				r.t.Fatalf("connection ended while waiting for %s", kind)
			}
			if c, isClip := m.(*ipc.ClipControl); isClip && c.Kind == kind {
				return c
			}
			r.skipped = append(r.skipped, m)
		case <-deadline:
			r.t.Fatalf("no %s", kind)
		}
	}
}

// The user helper shares text and images with clipshare: clipboard is declared without clipboard_files, the policy
// kept from before capture_start applies, content flows both ways, the lock screen stops it, and stopping screen
// sharing stops watching and clears content y2-remote wrote (all of it, D12)
func TestClipboardSharing(t *testing.T) {
	share := &fakeShare{}
	var secure, known atomic.Bool
	known.Store(true)
	r := newRig(t, func(c *Config) {
		c.ClipShare = share
		c.ForegroundPoll = 10 * time.Millisecond
		c.InputDesktopSecure = func() (bool, bool) { return secure.Load(), known.Load() }
	})
	rem := r.gw.Remote()
	if !rem.Has(ipc.CapClipboard) || rem.Has(ipc.CapClipboardFiles) {
		t.Fatalf("capabilities %v", rem.Capabilities)
	}
	r.send(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: clipPolicy()})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.counts()

	// client -> host
	text := []byte("hunter2 from the client")
	r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: int64(len(text))}}})
	r.expectClip(ipc.ClipAccept)
	r.send(&ipc.ClipData{ID: 1, Item: 0, Offset: 0, Data: text})
	r.send(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1})
	r.expectClip(ipc.ClipDone)
	share.mu.Lock()
	if len(share.set) != 1 || string(share.set[0].Types["text/plain;charset=utf-8"]) != string(text) {
		t.Fatalf("host clipboard %+v", share.set)
	}
	share.mu.Unlock()

	// host -> client
	share.copyOnHost("copied on the host")
	if a := r.expectClip(ipc.ClipAvailable); a.ClipKind != ipc.ClipText {
		t.Fatalf("clip_available %+v", a)
	}
	r.send(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText})
	if o := r.expectClip(ipc.ClipOffer); o.ID != 2 {
		t.Fatalf("offer %+v", o)
	}
	r.send(&ipc.ClipControl{Kind: ipc.ClipAccept, ID: 2})
	r.expectClip(ipc.ClipEnd)

	// files are refused (not shared on Windows yet)
	r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 3, ClipKind: ipc.ClipFile, Items: []ipc.ClipItem{{Size: 1, Name: "a"}}})
	if rj := r.expectClip(ipc.ClipReject); rj.ID != 3 || rj.Reason != "disabled" {
		t.Fatalf("file offer: %+v", rj)
	}

	// the lock screen (or a desktop that cannot be read) stops sharing
	known.Store(false)
	time.Sleep(60 * time.Millisecond)
	r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 4, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: 1}}})
	if rj := r.expectClip(ipc.ClipReject); rj.ID != 4 || rj.Reason != "locked" {
		t.Fatalf("offer while locked: %+v", rj)
	}
	known.Store(true)
	time.Sleep(60 * time.Millisecond)
	r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 5, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: 1}}})
	r.expectClip(ipc.ClipAccept)
	r.send(&ipc.ClipControl{Kind: ipc.ClipAbort, ID: 5, Reason: "canceled"})

	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
	r.counts()
	share.mu.Lock()
	if share.watches != 1 || share.stops != 1 || share.fn != nil {
		t.Fatalf("watch %d, stop %d", share.watches, share.stops)
	}
	share.mu.Unlock()
	r.clip.mu.Lock()
	if !slices.Equal(r.clip.clearAll, []bool{true}) {
		t.Fatalf("clears %v (want one, of everything y2-remote wrote)", r.clip.clearAll)
	}
	r.clip.mu.Unlock()
	if strings.Contains(r.logs.String(), "hunter2") || strings.Contains(r.logs.String(), "copied on the host") {
		t.Fatalf("clipboard content logged:\n%s", r.logs.String())
	}
}

// While a password field has the focus, nothing new is exchanged through the clipboard in either direction
func TestClipboardSharingInPasswordField(t *testing.T) {
	share := &fakeShare{}
	var password atomic.Bool
	r := newRig(t, func(c *Config) {
		c.ClipShare = share
		c.ForegroundPoll = 5 * time.Millisecond
		c.PasswordFocused = func(bool) (bool, bool) { return password.Load(), true }
	})
	r.send(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: clipPolicy()})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.expect(ipc.CtrlInputScene)
	password.Store(true)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.ScenePassword { // without any input from the client
		t.Fatalf("scene %+v", sc)
	}
	r.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: 1}}})
	if rj := r.expectClip(ipc.ClipReject); rj.ID != 1 {
		t.Fatalf("%+v", rj)
	}
	r.skipped = nil
	share.copyOnHost("copied in the password field")
	r.counts()
	for _, m := range r.skipped {
		if c, ok := m.(*ipc.ClipControl); ok && c.Kind == ipc.ClipAvailable {
			t.Fatal("the host's content was announced while a password field had the focus")
		}
	}
	password.Store(false)
	r.expectClip(ipc.ClipAvailable)
}

// Switching away from the clipboard text method clears committed text only, not content from clipboard sharing
func TestTextMethodSwitchKeepsSharedContent(t *testing.T) {
	r := newRig(t, func(c *Config) { c.ClipShare = &fakeShare{} })
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodClipboard})
	r.expect(ipc.CtrlTextMethod)
	r.send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: ipc.TextMethodKeyEvent})
	r.counts()
	r.clip.mu.Lock()
	defer r.clip.mu.Unlock()
	if !slices.Equal(r.clip.clearAll, []bool{false}) {
		t.Fatalf("clears %v", r.clip.clearAll)
	}
}

// While the input desktop is not the user's desktop (or cannot be read), the user helper reports the locked scene,
// drops key presses and committed text (key releases still go out), and reports normal again afterwards
func TestUserHelperOnLockScreen(t *testing.T) {
	var locked atomic.Bool
	r := newRig(t, func(c *Config) {
		c.RefreshWaits = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
		c.ForegroundPoll = 10 * time.Millisecond
		c.InputDesktopSecure = func() (bool, bool) { return locked.Load(), true }
	})
	r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("first scene %+v", sc)
	}
	r.send(&ipc.Key{Code: "ShiftLeft", Down: true}) // held when the desktop switches
	r.counts()
	r.sender.take()
	locked.Store(true)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneLocked {
		t.Fatalf("scene while locked %+v", sc)
	}
	r.send(&ipc.Key{Code: "KeyA", Down: true})
	r.send(&ipc.Text{Text: "hunter2"})
	r.send(&ipc.Key{Code: "KeyA", Down: false})
	r.send(&ipc.Key{Code: "ShiftLeft", Down: false})
	r.counts()
	ev := r.sender.take()
	if len(ev) != 1 || ev[0].Flags&input.KeyUp == 0 {
		t.Fatalf("injected while locked (want only the Shift release): %+v", ev)
	}
	locked.Store(false)
	if sc := r.expect(ipc.CtrlInputScene); sc.Scene != ipc.SceneNormal {
		t.Fatalf("scene after unlocking %+v", sc)
	}
	r.send(&ipc.Key{Code: "KeyA", Down: true})
	r.counts()
	if ev := r.sender.take(); len(ev) != 1 {
		t.Fatalf("not injected after unlocking: %+v", ev)
	}
	// back on the user's desktop, the whole screen is taken again (no wake configured here, so these are the only ones)
	deadline := time.Now().Add(2 * time.Second)
	for r.rf.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := r.rf.Load(); n != 2 {
		t.Fatalf("%d refresh commands after unlocking", n)
	}
}

// The user helper keeps the display awake during screen sharing and wakes it at the start; the secure helper does not
func TestKeepAwakeAndWake(t *testing.T) {
	var wakes, running atomic.Int32
	mod := func(c *Config) {
		c.RefreshWaits = []time.Duration{5 * time.Millisecond, 5 * time.Millisecond}
		c.WakeDisplay = func() error { wakes.Add(1); return nil }
		c.KeepAwake = func(ctx context.Context) { running.Add(1); <-ctx.Done(); running.Add(-1) }
	}
	r := newRig(t, mod)
	for i := 1; i <= 2; i++ {
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
		r.counts()
		// Wait for the state instead of a fixed time: Windows timers tick every 15.6 ms, so the two 5 ms refresh waits
		// can take over 30 ms on a CI runner
		if !eventually(func() bool { return wakes.Load() == int32(i) && running.Load() == 1 }) {
			t.Fatalf("period %d: wakes %d, keep-awake running %d", i, wakes.Load(), running.Load())
		}
		// after the wake, the whole screen is taken again (twice per period)
		if !eventually(func() bool { return r.rf.Load() == int32(2*i) }) {
			t.Fatalf("period %d: %d refresh commands", i, r.rf.Load())
		}
		r.send(&ipc.Control{Kind: ipc.CtrlCaptureStop})
		r.counts()
		if !eventually(func() bool { return running.Load() == 0 }) {
			t.Fatal("keep-awake still running after screen sharing stopped")
		}
	}
	// No more refresh commands than two per period (checked after the waits above had time to finish)
	time.Sleep(50 * time.Millisecond)
	if n := r.rf.Load(); n != 4 {
		t.Fatalf("%d refresh commands after two periods, want 4", n)
	}
	st := &desktop.State{}
	st.Set(true)
	r2 := newRig(t, func(c *Config) { mod(c); c.Secure, c.Desktop, c.Clipboard = true, st, nil })
	r2.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r2.counts()
	// Checks that something does not happen: wait longer than the refresh waits take on Windows (see above)
	time.Sleep(100 * time.Millisecond)
	if wakes.Load() != 2 || running.Load() != 0 || r2.rf.Load() != 0 {
		t.Fatal("the secure helper woke the display, kept it awake or refreshed")
	}
	// a failed wake (access denied) does not refresh
	r3 := newRig(t, func(c *Config) { mod(c); c.WakeDisplay = func() error { return errors.New("access denied") } })
	r3.send(&ipc.Control{Kind: ipc.CtrlCaptureStart})
	r3.counts()
	time.Sleep(100 * time.Millisecond)
	if r3.rf.Load() != 0 {
		t.Fatal("refreshed after a failed wake")
	}
}

// eventually reports whether cond becomes true within 2 seconds (checked every millisecond).
func eventually(cond func() bool) bool {
	end := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(end) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
	return true
}

// The secure helper never shares the clipboard, even if a ClipShare is given
func TestClipboardSharingNotInSecureHelper(t *testing.T) {
	share := &fakeShare{}
	r := newRig(t, func(c *Config) { c.Secure, c.Clipboard, c.ClipShare = true, nil, share })
	if r.gw.Remote().Has(ipc.CapClipboard) {
		t.Fatal("the secure helper declares clipboard")
	}
}
