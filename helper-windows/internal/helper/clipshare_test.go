package helper

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// The secure helper never shares the clipboard, even if a ClipShare is given
func TestClipboardSharingNotInSecureHelper(t *testing.T) {
	share := &fakeShare{}
	r := newRig(t, func(c *Config) { c.Secure, c.Clipboard, c.ClipShare = true, nil, share })
	if r.gw.Remote().Has(ipc.CapClipboard) {
		t.Fatal("the secure helper declares clipboard")
	}
}
