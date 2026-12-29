package rtc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func fullPolicy() ipc.ClipPolicy {
	return ipc.ClipPolicy{ToHost: []string{"text", "image", "file"}, ToClient: []string{"text", "image", "file"},
		MaxText: 1 << 20, MaxImage: 32 << 20, MaxFile: 256 << 20, MaxFiles: 20, MaxTotal: 1 << 30, Rate: 8 << 20}
}

// With CopyByTapOnly every clip_available says "manual", and nothing else does
func TestCopyByTapOnly(t *testing.T) {
	avail := &ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: 3}}}
	for _, c := range []struct {
		tap  bool
		m    *ipc.ClipControl
		want string
	}{
		{false, avail, `{"type":"clip_available","kind":"text","items":[{"size":3}]}`},
		{true, avail, `{"type":"clip_available","kind":"text","items":[{"size":3}],"manual":true}`},
		{true, &ipc.ClipControl{Kind: ipc.ClipEnd, ID: 1}, `{"type":"clip_end","id":1}`},
		// the client shows the names of received files: they come from the helper
		{false, &ipc.ClipControl{Kind: ipc.ClipDone, ID: 1, Names: []string{"a (2).txt"}}, `{"type":"clip_done","id":1,"names":["a (2).txt"]}`},
		{true, &ipc.ClipControl{Kind: ipc.ClipDone, ID: 1, Names: []string{"a (2).txt"}}, `{"type":"clip_done","id":1}`},
	} {
		p := testPeer(nopSink{}, InputRate)
		if c.tap {
			p.CopyByTapOnly()
		}
		if b, err := json.Marshal(p.clipClientMsg(c.m)); err != nil || string(b) != c.want {
			t.Errorf("got %s (%v), want %s", b, err, c.want)
		}
	}
}

// Text messages on the clipboard channel are limited in number
func TestClipMessageRate(t *testing.T) {
	p := testPeer(nopSink{}, InputRate)
	for i := range ClipMessageBurst {
		if err := p.handleClip([]byte(`{"type":"clip_abort","id":1,"reason":"canceled"}`), true); errors.Is(err, errClipRate) {
			t.Fatalf("message %d was refused", i+1)
		}
	}
	if err := p.handleClip([]byte(`{"type":"clip_abort","id":1,"reason":"canceled"}`), true); !errors.Is(err, errClipRate) {
		t.Fatalf("over the limit: %v", err)
	}
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTracker(p ipc.ClipPolicy) (*ClipTracker, *clock) {
	c := &clock{t: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	return NewClipTracker(p, c.now), c
}

// describe turns outputs into short strings: "helper:clip_offer#1", "client:clip_reject#1:busy", "client:chunk#1".
func describe(outs []clipOut) []string {
	var s []string
	for _, o := range outs {
		switch {
		case o.helper != nil:
			switch v := o.helper.(type) {
			case *ipc.ClipControl:
				s = append(s, ctrlDesc("helper", v))
			case *ipc.ClipData:
				s = append(s, fmt.Sprintf("helper:data#%d", v.ID))
			}
		case o.client != nil:
			s = append(s, ctrlDesc("client", o.client))
		case o.chunk != nil:
			d, err := ipc.ParseClipChunk(o.chunk)
			if err != nil {
				s = append(s, "client:badchunk")
			} else {
				s = append(s, fmt.Sprintf("client:chunk#%d", d.ID))
			}
		}
	}
	return s
}

func ctrlDesc(to string, c *ipc.ClipControl) string {
	d := to + ":" + c.Kind
	if c.ID != 0 {
		d += fmt.Sprintf("#%d", c.ID)
	}
	if c.Reason != "" {
		d += ":" + c.Reason
	}
	return d
}

func expectOuts(t *testing.T, outs []clipOut, want ...string) {
	t.Helper()
	got := describe(outs)
	if len(want) == 0 {
		want = nil
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("outputs\n got  %v\n want %v", got, want)
	}
}

func ctl(kind string, id uint32) *ipc.ClipControl { return &ipc.ClipControl{Kind: kind, ID: id} }

func offer(id uint32, kind string, sizes ...int64) *ipc.ClipControl {
	c := &ipc.ClipControl{Kind: ipc.ClipOffer, ID: id, ClipKind: kind}
	for i, n := range sizes {
		it := ipc.ClipItem{Size: n}
		if kind == ipc.ClipFile {
			it.Name = fmt.Sprintf("secret-name-%d.txt", i)
		}
		c.Items = append(c.Items, it)
	}
	return c
}

func chunk(id uint32, item uint16, off uint64, n int) *ipc.ClipData {
	return &ipc.ClipData{ID: id, Item: item, Offset: off, Data: bytes.Repeat([]byte{'x'}, n)}
}

func fromClient(t *testing.T, tr *ClipTracker, m any) ([]clipOut, error) {
	t.Helper()
	switch v := m.(type) {
	case *ipc.ClipControl:
		return tr.FromClient(ClipClientMsg{Ctrl: v})
	case *ipc.ClipData:
		return tr.FromClient(ClipClientMsg{Chunk: v})
	case *ClipRestrict:
		return tr.FromClient(ClipClientMsg{Restrict: v})
	}
	t.Fatalf("unknown message %T", m)
	return nil, nil
}

func mustClient(t *testing.T, tr *ClipTracker, m any, want ...string) {
	t.Helper()
	outs, err := fromClient(t, tr, m)
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	expectOuts(t, outs, want...)
}

func mustHelper(t *testing.T, tr *ClipTracker, m ipc.Message, want ...string) {
	t.Helper()
	outs, err := tr.FromHelper(m)
	if err != nil {
		t.Fatalf("unexpected error %v", err)
	}
	expectOuts(t, outs, want...)
}

// Client -> host: offer, accept, chunks of two files (one empty), end, done; counted once
func TestClipToHostHappyPath(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	mustClient(t, tr, offer(7, ipc.ClipFile, 20000, 0, 5), "helper:clip_offer#7")
	mustHelper(t, tr, ctl(ipc.ClipAccept, 7), "client:clip_accept#7")
	mustClient(t, tr, chunk(7, 0, 0, 16384), "helper:data#7")
	mustClient(t, tr, chunk(7, 0, 16384, 20000-16384), "helper:data#7")
	// item 1 is empty: no chunks; the next is item 2 at offset 0
	mustClient(t, tr, chunk(7, 2, 0, 5), "helper:data#7")
	mustClient(t, tr, ctl(ipc.ClipEnd, 7), "helper:clip_end#7")
	mustHelper(t, tr, &ipc.ClipControl{Kind: ipc.ClipDone, ID: 7, Names: []string{"a.txt", "b.txt", "c.txt"}}, "client:clip_done#7")
	if c := tr.Counts(); c != (ClipCounts{ToHost: ClipKindCounts{File: 1}}) {
		t.Fatalf("counts %+v", c)
	}
	// a new transfer may start
	mustClient(t, tr, offer(8, ipc.ClipText, 3), "helper:clip_offer#8")
}

// Host -> client: fetch, the helper's offer, accept, chunks, end, done
func TestClipToClientHappyPath(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	mustHelper(t, tr, &ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: ipc.ClipImage, Items: []ipc.ClipItem{{Size: 100}}},
		"client:clip_available")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 3, ClipKind: ipc.ClipImage}, "helper:clip_fetch#3")
	mustHelper(t, tr, offer(3, ipc.ClipImage, 100), "client:clip_offer#3")
	mustClient(t, tr, ctl(ipc.ClipAccept, 3), "helper:clip_accept#3")
	mustHelper(t, tr, chunk(3, 0, 0, 60), "client:chunk#3")
	mustHelper(t, tr, chunk(3, 0, 60, 40), "client:chunk#3")
	mustHelper(t, tr, ctl(ipc.ClipEnd, 3), "client:clip_end#3")
	mustClient(t, tr, ctl(ipc.ClipDone, 3), "helper:clip_done#3")
	if c := tr.Counts(); c != (ClipCounts{ToClient: ClipKindCounts{Image: 1}}) {
		t.Fatalf("counts %+v", c)
	}
}

// Rejections decided by the gateway: disabled, too_large (size, count, total), busy, invalid (id in use)
func TestClipRejections(t *testing.T) {
	pol := fullPolicy()
	pol.ToHost = []string{"text", "file"}
	pol.ToClient = []string{"text"}
	pol.MaxFiles, pol.MaxTotal, pol.MaxText = 2, 30, 10
	tr, _ := newTracker(pol)
	mustClient(t, tr, offer(1, ipc.ClipImage, 5), "client:clip_reject#1:disabled")
	mustClient(t, tr, offer(1, ipc.ClipText, 11), "client:clip_reject#1:too_large")
	mustClient(t, tr, offer(1, ipc.ClipFile, 1, 1, 1), "client:clip_reject#1:too_large")
	mustClient(t, tr, offer(1, ipc.ClipFile, 20, 20), "client:clip_reject#1:too_large")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipFile}, "client:clip_reject#2:disabled")
	// busy: one transfer per direction
	mustClient(t, tr, offer(1, ipc.ClipText, 5), "helper:clip_offer#1")
	mustClient(t, tr, offer(2, ipc.ClipText, 5), "client:clip_reject#2:busy")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 3, ClipKind: ipc.ClipText}, "helper:clip_fetch#3")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 4, ClipKind: ipc.ClipText}, "client:clip_reject#4:busy")
	// an id in use in the other direction
	tr2, _ := newTracker(fullPolicy())
	mustClient(t, tr2, offer(5, ipc.ClipText, 5), "helper:clip_offer#5")
	outs, err := fromClient(t, tr2, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 5, ClipKind: ipc.ClipText})
	if !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("err %v", err)
	}
	expectOuts(t, outs, "client:clip_reject#5:invalid")
	// the helper rejects: forwarded, and the direction is free again
	mustHelper(t, tr2, &ipc.ClipControl{Kind: ipc.ClipReject, ID: 5, Reason: "locked"}, "client:clip_reject#5:locked")
	mustClient(t, tr2, offer(6, ipc.ClipText, 5), "helper:clip_offer#6")
}

// Chunks out of order, past the announced size, before accept, and clip_end before all bytes abort the transfer
func TestClipChunkViolations(t *testing.T) {
	start := func() *ClipTracker {
		tr, _ := newTracker(fullPolicy())
		mustClient(t, tr, offer(9, ipc.ClipText, 100), "helper:clip_offer#9")
		return tr
	}
	// before accept: dropped (not part of a sending transfer)
	tr := start()
	if _, err := fromClient(t, tr, chunk(9, 0, 0, 10)); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("chunk before accept: %v", err)
	}
	cases := []struct {
		name string
		msgs []any
		want []string
	}{
		{"gap", []any{chunk(9, 0, 10, 10)}, []string{"client:clip_abort#9:error", "helper:clip_abort#9:error"}},
		{"wrong item", []any{chunk(9, 1, 0, 10)}, []string{"client:clip_abort#9:error", "helper:clip_abort#9:error"}},
		{"repeat", []any{chunk(9, 0, 0, 10), chunk(9, 0, 0, 10)}, []string{"client:clip_abort#9:error", "helper:clip_abort#9:error"}},
		{"past size", []any{chunk(9, 0, 0, 101)}, []string{"client:clip_abort#9:too_large", "helper:clip_abort#9:too_large"}},
		{"early end", []any{chunk(9, 0, 0, 50), ctl(ipc.ClipEnd, 9)}, []string{"client:clip_abort#9:error", "helper:clip_abort#9:error"}},
		{"past end", []any{chunk(9, 0, 0, 100), chunk(9, 1, 0, 1)}, []string{"client:clip_abort#9:error", "helper:clip_abort#9:error"}},
	}
	for _, c := range cases {
		tr := start()
		mustHelper(t, tr, ctl(ipc.ClipAccept, 9), "client:clip_accept#9")
		var outs []clipOut
		var err error
		for _, m := range c.msgs {
			outs, err = fromClient(t, tr, m)
		}
		if !errors.Is(err, ErrClipViolation) {
			t.Fatalf("%s: err %v", c.name, err)
		}
		expectOuts(t, outs, c.want...)
		// late chunks of the aborted transfer are dropped quietly
		outs, err = fromClient(t, tr, chunk(9, 0, 0, 1))
		if err != nil || len(outs) != 0 {
			t.Fatalf("%s: late chunk: %v %v", c.name, describe(outs), err)
		}
	}
}

// The helper is checked too: offers only for the pending fetch (kind and id), chunk order, and the client's limits
func TestClipHelperChecked(t *testing.T) {
	pol := fullPolicy()
	pol.MaxImage = 50
	tr, _ := newTracker(pol)
	// no fetch pending
	if _, err := tr.FromHelper(offer(1, ipc.ClipText, 5)); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("unsolicited offer: %v", err)
	}
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: ipc.ClipImage}, "helper:clip_fetch#1")
	if _, err := tr.FromHelper(offer(1, ipc.ClipText, 5)); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("offer of another kind: %v", err)
	}
	if _, err := tr.FromHelper(offer(2, ipc.ClipImage, 5)); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("offer with another id: %v", err)
	}
	// larger than the client's limit: rejected towards both
	mustHelper(t, tr, offer(1, ipc.ClipImage, 51), "helper:clip_reject#1:too_large", "client:clip_reject#1:too_large")
	// chunk order from the helper
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipImage}, "helper:clip_fetch#2")
	mustHelper(t, tr, offer(2, ipc.ClipImage, 50), "client:clip_offer#2")
	if _, err := tr.FromHelper(chunk(2, 0, 0, 10)); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("chunk before the client's accept: %v", err)
	}
	mustClient(t, tr, ctl(ipc.ClipAccept, 2), "helper:clip_accept#2")
	outs, err := tr.FromHelper(chunk(2, 0, 0, 51))
	if !errors.Is(err, ErrClipViolation) {
		t.Fatalf("too long chunk: %v", err)
	}
	expectOuts(t, outs, "client:clip_abort#2:too_large", "helper:clip_abort#2:too_large")
	// clip_available of a kind the client may not fetch is announced without details
	pol.ToClient = []string{"text"}
	tr2, _ := newTracker(pol)
	outs, err = tr2.FromHelper(&ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: ipc.ClipFile,
		Items: []ipc.ClipItem{{Size: 1, Name: "secret.pdf"}}})
	if err != nil || len(outs) != 1 || outs[0].client.ClipKind != "" || outs[0].client.Items != nil {
		t.Fatalf("disallowed clip_available: %+v %v", outs, err)
	}
}

// The gateway aborts a transfer towards the client when the channel buffers too much
func TestClipClientBufferLimit(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	buffered := uint64(0)
	tr.setBuffered(func() uint64 { return buffered })
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 4, ClipKind: ipc.ClipText}, "helper:clip_fetch#4")
	mustHelper(t, tr, offer(4, ipc.ClipText, 1000), "client:clip_offer#4")
	mustClient(t, tr, ctl(ipc.ClipAccept, 4), "helper:clip_accept#4")
	mustHelper(t, tr, chunk(4, 0, 0, 100), "client:chunk#4")
	buffered = ClipMaxClientBuffered
	outs, err := tr.FromHelper(chunk(4, 0, 100, 100))
	if !errors.Is(err, ErrClipViolation) {
		t.Fatal(err)
	}
	expectOuts(t, outs, "client:clip_abort#4:error", "helper:clip_abort#4:error")
}

// 30 s without progress aborts towards both sides; progress resets the timer
func TestClipStallTimeout(t *testing.T) {
	tr, clk := newTracker(fullPolicy())
	mustClient(t, tr, offer(1, ipc.ClipText, 100), "helper:clip_offer#1")
	mustHelper(t, tr, ctl(ipc.ClipAccept, 1), "client:clip_accept#1")
	clk.advance(29 * time.Second)
	expectOuts(t, tr.CheckStall())
	mustClient(t, tr, chunk(1, 0, 0, 10), "helper:data#1")
	clk.advance(29 * time.Second)
	expectOuts(t, tr.CheckStall())
	clk.advance(time.Second)
	expectOuts(t, tr.CheckStall(), "client:clip_abort#1:timeout", "helper:clip_abort#1:timeout")
	// a fetch waiting for the helper also times out
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText}, "helper:clip_fetch#2")
	clk.advance(ClipStallTimeout)
	expectOuts(t, tr.CheckStall(), "client:clip_abort#2:timeout", "helper:clip_abort#2:timeout")
}

// With CopyByTapOnly, text and images arrive soon after the tap or not at all, however steadily they come in
func TestClipTapDeadline(t *testing.T) {
	timeout := []string{"client:clip_abort#1:timeout", "helper:clip_abort#1:timeout"}
	start := func(t *testing.T, tapOnly bool, kind string, size int64) (*ClipTracker, *clock) {
		p := testPeer(nopSink{}, InputRate)
		tr, clk := newTracker(fullPolicy())
		p.clip = tr
		if tapOnly {
			p.CopyByTapOnly()
		}
		mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: kind}, "helper:clip_fetch#1")
		clk.advance(5 * time.Second)
		mustHelper(t, tr, offer(1, kind, size), "client:clip_offer#1")
		mustClient(t, tr, ctl(ipc.ClipAccept, 1), "helper:clip_accept#1")
		mustHelper(t, tr, chunk(1, 0, 0, 1), "client:chunk#1")
		return tr, clk
	}
	t.Run("checked every second", func(t *testing.T) {
		tr, clk := start(t, true, ipc.ClipText, 100)
		clk.advance(4 * time.Second)
		expectOuts(t, tr.CheckStall())
		clk.advance(2 * time.Second)
		expectOuts(t, tr.CheckStall(), timeout...)
	})
	t.Run("checked with every message", func(t *testing.T) {
		tr, clk := start(t, true, ipc.ClipText, 3)
		clk.advance(4 * time.Second)
		mustHelper(t, tr, chunk(1, 0, 1, 1), "client:chunk#1")
		clk.advance(2 * time.Second)
		mustHelper(t, tr, chunk(1, 0, 2, 1), timeout...)
		tr, clk = start(t, true, ipc.ClipText, 1)
		clk.advance(6 * time.Second)
		mustHelper(t, tr, ctl(ipc.ClipEnd, 1), timeout...)
	})
	t.Run("late offer", func(t *testing.T) {
		tr, clk := newTracker(fullPolicy())
		tr.tapOnly = true
		mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: ipc.ClipText}, "helper:clip_fetch#1")
		clk.advance(clipTapTime)
		mustHelper(t, tr, offer(1, ipc.ClipText, 1), timeout...)
	})
	t.Run("a large image has more time", func(t *testing.T) {
		tr, clk := start(t, true, ipc.ClipImage, 32<<20) // 10 + 16 seconds after the fetch
		clk.advance(20 * time.Second)
		expectOuts(t, tr.CheckStall())
		clk.advance(time.Second)
		expectOuts(t, tr.CheckStall(), timeout...)
	})
	t.Run("a low clipboard-rate has more time", func(t *testing.T) {
		pol := fullPolicy()
		pol.Rate = ipc.MinClipRate
		tr, clk := newTracker(pol)
		tr.tapOnly = true
		mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 1, ClipKind: ipc.ClipImage}, "helper:clip_fetch#1")
		mustHelper(t, tr, offer(1, ipc.ClipImage, 4<<20), "client:clip_offer#1") // 16 seconds at this rate
		mustClient(t, tr, ctl(ipc.ClipAccept, 1), "helper:clip_accept#1")
		mustHelper(t, tr, chunk(1, 0, 0, 1), "client:chunk#1")
		clk.advance(25 * time.Second)
		expectOuts(t, tr.CheckStall())
		clk.advance(time.Second)
		expectOuts(t, tr.CheckStall(), timeout...)
	})
	t.Run("the browser may take its time", func(t *testing.T) {
		tr, clk := start(t, true, ipc.ClipText, 1)
		mustHelper(t, tr, ctl(ipc.ClipEnd, 1), "client:clip_end#1")
		clk.advance(29 * time.Second)
		expectOuts(t, tr.CheckStall())
		mustClient(t, tr, ctl(ipc.ClipDone, 1), "helper:clip_done#1")
	})
	for name, c := range map[string]struct {
		tapOnly bool
		kind    string
	}{"other helpers": {false, ipc.ClipText}, "downloads": {true, ipc.ClipFile}} {
		t.Run(name, func(t *testing.T) {
			tr, clk := start(t, c.tapOnly, c.kind, 100)
			for i := range 20 {
				clk.advance(20 * time.Second)
				expectOuts(t, tr.CheckStall())
				mustHelper(t, tr, chunk(1, 0, uint64(i+1), 1), "client:chunk#1")
			}
		})
	}
}

// A device restriction can only remove kinds: it cannot enable what the server disabled
func TestClipRestrictCannotEnable(t *testing.T) {
	pol := fullPolicy()
	pol.ToHost = []string{"text"}
	pol.ToClient = []string{}
	tr, _ := newTracker(pol)
	outs, err := fromClient(t, tr, &ClipRestrict{ToHost: []string{"text", "image", "file"}, ToClient: []string{"text", "image", "file"}})
	if err != nil || len(outs) != 1 {
		t.Fatalf("%v %v", describe(outs), err)
	}
	eff := outs[0].helper.(*ipc.ClipControl).Policy
	if !reflect.DeepEqual(eff.ToHost, []string{"text"}) || len(eff.ToClient) != 0 || eff.ToClient == nil {
		t.Fatalf("effective policy %+v", eff)
	}
	mustClient(t, tr, offer(1, ipc.ClipImage, 5), "client:clip_reject#1:disabled")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText}, "client:clip_reject#2:disabled")
	// the device removes text too; a running text transfer is aborted
	mustClient(t, tr, offer(3, ipc.ClipText, 5), "helper:clip_offer#3")
	outs, err = fromClient(t, tr, &ClipRestrict{ToHost: []string{}, ToClient: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	expectOuts(t, outs, "helper:clip_policy", "client:clip_abort#3:canceled", "helper:clip_abort#3:canceled")
	mustClient(t, tr, offer(4, ipc.ClipText, 5), "client:clip_reject#4:disabled")
	// the server policy the client sees stays the server's
	expectOuts(t, tr.Open(), "client:clip_policy")
	if got := tr.Open()[0].client.Policy.ToHost; !reflect.DeepEqual(got, []string{"text"}) {
		t.Fatalf("server policy to the client: %v", got)
	}
}

// A server policy change goes to the client (server policy) and the helper (effective), and aborts what is no longer
// allowed
func TestClipServerPolicyChange(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	mustClient(t, tr, &ClipRestrict{ToHost: []string{"file"}, ToClient: []string{"text", "image", "file"}}, "helper:clip_policy")
	mustClient(t, tr, offer(1, ipc.ClipFile, 5), "helper:clip_offer#1")
	pol := fullPolicy()
	pol.ToHost = []string{"text", "image"}
	outs := tr.SetServerPolicy(pol)
	expectOuts(t, outs, "client:clip_policy", "helper:clip_policy", "client:clip_abort#1:canceled", "helper:clip_abort#1:canceled")
	if got := outs[0].client.Policy.ToHost; !reflect.DeepEqual(got, []string{"text", "image"}) {
		t.Fatalf("client gets the server policy: %v", got)
	}
	if got := outs[1].helper.(*ipc.ClipControl).Policy.ToHost; len(got) != 0 {
		t.Fatalf("helper gets server ∩ device: %v", got)
	}
}

// Closing the peer aborts running transfers towards the helper (disconnected); nothing is handled afterwards
func TestClipCloseAbortsTowardsHelper(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	mustClient(t, tr, offer(1, ipc.ClipText, 5), "helper:clip_offer#1")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText}, "helper:clip_fetch#2")
	expectOuts(t, tr.Close(), "helper:clip_abort#1:disconnected", "helper:clip_abort#2:disconnected")
	expectOuts(t, tr.Close())
	mustClient(t, tr, offer(3, ipc.ClipText, 5))
}

// Aborts from either side are passed on; counts only count clip_done
func TestClipAbortsAndCounts(t *testing.T) {
	tr, _ := newTracker(fullPolicy())
	mustClient(t, tr, offer(1, ipc.ClipText, 5), "helper:clip_offer#1")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipAbort, ID: 1, Reason: "canceled"}, "helper:clip_abort#1:canceled")
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipFile}, "helper:clip_fetch#2")
	mustHelper(t, tr, &ipc.ClipControl{Kind: ipc.ClipAbort, ID: 2, Reason: "locked"}, "client:clip_abort#2:locked")
	for i := uint32(10); i < 13; i++ {
		mustClient(t, tr, offer(i, ipc.ClipText, 1), fmt.Sprintf("helper:clip_offer#%d", i))
		mustHelper(t, tr, ctl(ipc.ClipAccept, i), fmt.Sprintf("client:clip_accept#%d", i))
		mustClient(t, tr, chunk(i, 0, 0, 1), fmt.Sprintf("helper:data#%d", i))
		mustClient(t, tr, ctl(ipc.ClipEnd, i), fmt.Sprintf("helper:clip_end#%d", i))
		mustHelper(t, tr, ctl(ipc.ClipDone, i), fmt.Sprintf("client:clip_done#%d", i))
	}
	if c := tr.Counts(); c != (ClipCounts{ToHost: ClipKindCounts{Text: 3}}) {
		t.Fatalf("counts %+v", c)
	}
	// the record has only numbers per direction and kind
	b, _ := json.Marshal(tr.Counts())
	if string(b) != `{"to_host":{"text":3,"image":0,"file":0},"to_client":{"text":0,"image":0,"file":0}}` {
		t.Fatalf("%s", b)
	}
	// clip_done with names from the client is not expected
	mustClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 20, ClipKind: ipc.ClipText}, "helper:clip_fetch#20")
	mustHelper(t, tr, offer(20, ipc.ClipText, 1), "client:clip_offer#20")
	mustClient(t, tr, ctl(ipc.ClipAccept, 20), "helper:clip_accept#20")
	mustHelper(t, tr, chunk(20, 0, 0, 1), "client:chunk#20")
	mustHelper(t, tr, ctl(ipc.ClipEnd, 20), "client:clip_end#20")
	if _, err := fromClient(t, tr, &ipc.ClipControl{Kind: ipc.ClipDone, ID: 20, Names: []string{"x"}}); !errors.Is(err, ErrClipUnexpected) {
		t.Fatalf("clip_done with names: %v", err)
	}
}

// Pacing: the burst passes at once, then each chunk waits for its share of the rate
func TestClipPacing(t *testing.T) {
	pol := fullPolicy()
	pol.Rate = 1 << 20
	tr, clk := newTracker(pol)
	for range clipPaceBurst / ipc.MaxClipChunk {
		if w := tr.PaceWait(ipc.MaxClipChunk); w != 0 {
			t.Fatalf("burst waited %v", w)
		}
	}
	if w := tr.PaceWait(ipc.MaxClipChunk); w != time.Second/64 {
		t.Fatalf("wait %v", w)
	}
	clk.advance(time.Second / 64)
	if w := tr.PaceWait(ipc.MaxClipChunk); w != time.Second/64 {
		t.Fatalf("wait after paying the debt %v", w)
	}
	clk.advance(time.Hour)
	if w := tr.PaceWait(ipc.MaxClipChunk); w != 0 {
		t.Fatalf("after a pause %v", w)
	}
}

func TestParseClipboardMessage(t *testing.T) {
	good := []string{
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":5}]}`,
		`{"type":"clip_offer","id":2147483647,"kind":"file","items":[{"size":0,"name":"a.txt"},{"size":3,"name":"b"}]}`,
		`{"type":"clip_fetch","id":3,"kind":"image"}`,
		`{"type":"clip_accept","id":3}`,
		`{"type":"clip_reject","id":3,"reason":"too_large"}`,
		`{"type":"clip_end","id":3}`,
		`{"type":"clip_done","id":3}`,
		`{"type":"clip_abort","id":3,"reason":"canceled"}`,
		`{"type":"clip_restrict","to_host":[],"to_client":["file","text"]}`,
	}
	for _, s := range good {
		if _, err := ParseClipboardMessage([]byte(s), true); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	m, _ := ParseClipboardMessage([]byte(good[8]), true)
	if !reflect.DeepEqual(m.Restrict.ToClient, []string{"text", "file"}) || m.Restrict.ToHost == nil {
		t.Errorf("restrict %+v", m.Restrict)
	}
	bad := []string{
		``, `{}`, `null`, `[]`, `{"type":"clip_offer"}`,
		`{"type":"clip_policy","policy":{"to_host":[],"to_client":[],"max_text":1,"max_image":1,"max_file":1,"max_files":1,"max_total":1,"rate":262144}}`,
		`{"type":"clip_available"}`,
		`{"type":"clip_offer","id":0,"kind":"text","items":[{"size":5}]}`,
		`{"type":"clip_offer","id":2147483648,"kind":"text","items":[{"size":5}]}`,
		`{"type":"clip_offer","id":1,"kind":"html","items":[{"size":5}]}`,
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":5},{"size":5}]}`,
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":-1}]}`,
		`{"type":"clip_offer","id":1,"kind":"file","items":[{"size":1}]}`,
		`{"type":"clip_offer","id":1,"kind":"file","items":[{"size":1,"name":"a\u0000b"}]}`,
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":5,"extra":1}]}`,
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":5}],"to_host":[]}`,
		`{"type":"clip_accept","id":1} {}`,
		`{"type":"clip_reject","id":1,"reason":"because"}`,
		`{"type":"clip_restrict","to_host":["text"]}`,
		`{"type":"clip_restrict","to_host":["text","text"],"to_client":[]}`,
		`{"type":"clip_restrict","to_host":["html"],"to_client":[]}`,
		`{"type":"clip_restrict","id":1,"to_host":[],"to_client":[]}`,
		"{\"type\":\"clip_accept\",\"id\":1,\"x\":\"\xff\"}",
		`{"type":"clip_accept","id":1,"unknown":true}`,
	}
	for _, s := range bad {
		if _, err := ParseClipboardMessage([]byte(s), true); !errors.Is(err, ErrClipMalformed) {
			t.Errorf("%q accepted (%v)", s, err)
		}
	}
	if _, err := ParseClipboardMessage([]byte(`{"type":"clip_accept","id":1`+strings.Repeat(" ", ipc.MaxClipControl)+`}`), true); err == nil {
		t.Error("oversized JSON accepted")
	}
	// binary: one chunk with 1..16 KiB of data
	okChunk := ipc.AppendClipChunk(nil, chunk(1, 0, 0, ipc.MaxClipChunk))
	if m, err := ParseClipboardMessage(okChunk, false); err != nil || m.Chunk == nil {
		t.Errorf("chunk: %v", err)
	}
	for _, b := range [][]byte{nil, okChunk[:14], append(okChunk, 'x'), ipc.AppendClipChunk(nil, chunk(0, 0, 0, 1)),
		ipc.AppendClipChunk(nil, chunk(1, 100, 0, 1))} {
		if _, err := ParseClipboardMessage(b, false); !errors.Is(err, ErrClipMalformed) {
			t.Errorf("binary %d bytes accepted (%v)", len(b), err)
		}
	}
}

// Through the peer: binary messages are accepted only on the clipboard channel; the clipboard channel takes text up
// to MaxClipControl (other channels keep 8 KiB); errors logged contain nothing about the transfer
func TestPeerClipboardChannel(t *testing.T) {
	rec := &recSink{}
	p := testPeer(rec, InputRate)
	pol := fullPolicy()
	pol.MaxFiles = ipc.MaxClipItems
	p.clip, _ = newTracker(pol)
	p.clipSleep = func(time.Duration) {}
	logs := &logBuf{}
	p.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	name := "very-secret-report-name.pdf"
	long := `{"type":"clip_offer","id":1,"kind":"file","items":[`
	for i := range 90 {
		if i > 0 {
			long += ","
		}
		long += fmt.Sprintf(`{"size":1,"name":"%s-%03d-%s"}`, strings.Repeat("n", 40), i, name)
	}
	long += `]}`
	if len(long) <= maxDCMessage {
		t.Fatalf("test offer is only %d bytes", len(long))
	}
	if err := p.handle(LabelClipboard, webrtc.DataChannelMessage{IsString: true, Data: []byte(long)}); err != nil {
		t.Fatalf("large offer: %v", err)
	}
	if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"CLIP_CONTROL"}) {
		t.Fatalf("sent %v", got)
	}
	if err := p.handle(LabelInput, webrtc.DataChannelMessage{IsString: false, Data: []byte(`{}`)}); err == nil {
		t.Fatal("binary accepted on input")
	}
	if err := p.handle(LabelControl, webrtc.DataChannelMessage{IsString: true, Data: []byte(long)}); err == nil {
		t.Fatal("large message accepted on control")
	}
	// a malformed message with a name in it: the error says nothing about it
	err := p.handle(LabelClipboard, webrtc.DataChannelMessage{IsString: true,
		Data: []byte(`{"type":"clip_offer","id":2,"kind":"file","items":[{"size":-5,"name":"` + name + `"}]}`)})
	if !errors.Is(err, ErrClipMalformed) || strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "-5") {
		t.Fatalf("error %v", err)
	}
	if strings.Contains(logs.String(), name) || strings.Contains(logs.String(), "size") {
		t.Fatalf("log mentions the transfer: %s", logs)
	}
}

// The peer does not count keys and text, and does not write the input path line for them, when the helper counts
func TestHelperCountsInput(t *testing.T) {
	for _, helper := range []bool{false, true} {
		sink := &recSink{}
		p := testPeer(sink, 1000)
		p.hooks.TextMethod = func() string { return ipc.TextMethodIBus }
		p.hooks.HelperCounts = func() bool { return helper }
		logs := &logBuf{}
		p.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		seq := 0
		in := func(body string) {
			t.Helper()
			seq++
			if err := send(t, p, LabelInput, fmt.Sprintf(`{"seq":%d,%s}`, seq, body)); err != nil {
				t.Fatal(err)
			}
		}
		in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
		in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
		in(`"t":"text","text":"abc","src":"compositionend"`)
		in(`"t":"key","code":"KeyB","down":true,"src":"keyfield.start"`)
		in(`"t":"key","code":"KeyB","down":false,"src":"keyfield"`)
		in(`"t":"button","x":0.5,"y":0.5,"b":1,"src":"pointerdown"`)
		in(`"t":"wheel","x":0.5,"y":0.5,"dy":120,"src":"wheel"`)
		got := p.InputCounts()
		want := InputCounts{Keys: 1, KeyFieldSends: 1, TextIBus: 1, TextIBusChars: 3, Buttons: 1, Wheels: 1}
		if helper {
			want = InputCounts{KeyFieldSends: 1, Buttons: 1, Wheels: 1}
		}
		if got != want {
			t.Fatalf("helper=%v: counts %+v want %+v", helper, got, want)
		}
		out := logs.String()
		keyOrText := strings.Contains(out, "src=keydown") || strings.Contains(out, "src=compositionend")
		if keyOrText == helper {
			t.Fatalf("helper=%v: input path lines for keys/text: %s", helper, out)
		}
		if !strings.Contains(out, "src=pointerdown") {
			t.Fatalf("helper=%v: buttons are still logged at debug: %s", helper, out)
		}
		if len(sink.sent()) != 7 {
			t.Fatalf("all input reaches the helper: %d", len(sink.sent()))
		}
	}
}

// keySink is a Sink that also records the source of each KEY (KeySink).
type keySink struct {
	recSink
	sources []string
}

func (k *keySink) SendKey(m *ipc.Key, source string) error {
	k.mu.Lock()
	k.sources = append(k.sources, source)
	k.mu.Unlock()
	return k.Send(m)
}

// Keys go to a KeySink with their source: keyfield for the key-input field, direct otherwise; other input uses Send
func TestKeySourcePassed(t *testing.T) {
	sink := &keySink{}
	p := testPeer(sink, 1000)
	p.hooks.TextMethod = func() string { return ipc.TextMethodIBus }
	seq := 0
	in := func(body string) {
		t.Helper()
		seq++
		if err := send(t, p, LabelInput, fmt.Sprintf(`{"seq":%d,%s}`, seq, body)); err != nil {
			t.Fatal(err)
		}
	}
	in(`"t":"key","code":"KeyA","down":true,"src":"keydown"`)
	in(`"t":"key","code":"KeyA","down":false,"src":"keyup"`)
	in(`"t":"key","code":"KeyB","down":true,"src":"keyfield.start"`)
	in(`"t":"key","code":"KeyB","down":false,"src":"keyfield"`)
	in(`"t":"text","text":"abc","src":"compositionend"`)
	in(`"t":"key","code":"KeyC","down":true`) // no src: direct
	want := []string{ipc.KeySourceDirect, ipc.KeySourceDirect, ipc.KeySourceKeyField, ipc.KeySourceKeyField,
		ipc.KeySourceDirect}
	if fmt.Sprint(sink.sources) != fmt.Sprint(want) {
		t.Fatalf("sources %v want %v", sink.sources, want)
	}
	if len(sink.sent()) != 6 {
		t.Fatalf("all input reaches the helper: %d", len(sink.sent()))
	}
}
