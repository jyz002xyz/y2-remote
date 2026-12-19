package rtc

import (
	"errors"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// FuzzClipboardMessage feeds arbitrary text and binary messages of the clipboard channel to the parser and, when they
// parse, to a tracker in a transfer of each direction. Nothing may panic; errors are only the fixed ErrClip* values.
func FuzzClipboardMessage(f *testing.F) {
	for _, s := range []string{
		`{"type":"clip_offer","id":1,"kind":"text","items":[{"size":5}]}`,
		`{"type":"clip_fetch","id":2,"kind":"file"}`,
		`{"type":"clip_restrict","to_host":["text"],"to_client":[]}`,
		`{"type":"clip_end","id":1}`,
		`{"type":"clip_abort","id":1,"reason":"timeout"}`,
	} {
		f.Add([]byte(s), true)
	}
	f.Add(ipc.AppendClipChunk(nil, chunk(1, 0, 0, 5)), false)
	f.Add(ipc.AppendClipChunk(nil, chunk(1, 0, 3, 2)), false)
	f.Fuzz(func(t *testing.T, data []byte, isString bool) {
		m, err := ParseClipboardMessage(data, isString)
		if err != nil {
			if !errors.Is(err, ErrClipMalformed) {
				t.Fatalf("unexpected error %v", err)
			}
			return
		}
		n := 0
		for _, set := range []bool{m.Ctrl != nil, m.Restrict != nil, m.Chunk != nil} {
			if set {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("%d parts set", n)
		}
		tr, _ := newTracker(fullPolicy())
		_, _ = tr.FromClient(ClipClientMsg{Ctrl: offer(1, ipc.ClipText, 5)})
		_, _ = tr.FromHelper(ctl(ipc.ClipAccept, 1))
		_, _ = tr.FromClient(ClipClientMsg{Ctrl: &ipc.ClipControl{Kind: ipc.ClipFetch, ID: 2, ClipKind: ipc.ClipText}})
		outs, err := tr.FromClient(m)
		if err != nil && !errors.Is(err, ErrClipUnexpected) && !errors.Is(err, ErrClipViolation) && !errors.Is(err, ErrClipMalformed) {
			t.Fatalf("unexpected error %v", err)
		}
		for _, o := range outs {
			if c := o.client; c != nil {
				if err := c.Validate(); err != nil {
					t.Fatalf("invalid message to the client: %v", err)
				}
			}
			if h := o.helper; h != nil {
				if err := h.Validate(); err != nil {
					t.Fatalf("invalid message to the helper: %v", err)
				}
			}
		}
	})
}
