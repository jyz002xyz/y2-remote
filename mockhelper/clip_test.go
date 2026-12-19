package main

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type recorder struct {
	mu   sync.Mutex
	msgs []ipc.Message
}

func (r *recorder) send(m ipc.Message) error {
	if err := m.Validate(); err != nil {
		panic(err)
	}
	if d, ok := m.(*ipc.ClipData); ok {
		c := *d
		c.Data = bytes.Clone(d.Data)
		m = &c
	}
	r.mu.Lock()
	r.msgs = append(r.msgs, m)
	r.mu.Unlock()
	return nil
}

func (r *recorder) take() []ipc.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.msgs
	r.msgs = nil
	return m
}

func kinds(ms []ipc.Message) []string {
	var out []string
	for _, m := range ms {
		if c, ok := m.(*ipc.ClipControl); ok {
			out = append(out, c.Kind+" "+c.Reason+" "+c.ClipKind)
		}
	}
	return out
}

func eqs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %q want %q", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}

func policy() *ipc.ClipPolicy {
	return &ipc.ClipPolicy{ToHost: []string{"text", "file"}, ToClient: []string{"text", "file"}, MaxText: 1 << 20,
		MaxImage: 1 << 20, MaxFile: 1 << 20, MaxFiles: 5, MaxTotal: 4 << 20, Rate: 1 << 20}
}

// Content from the client becomes the mock host clipboard and can be fetched back
func TestMockClipRoundTrip(t *testing.T) {
	r := &recorder{}
	m := newMockClip(r.send)
	m.handle(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 1, ClipKind: "text", Items: []ipc.ClipItem{{Size: 3}}})
	eqs(t, kinds(r.take()), "clip_reject disabled ")
	m.handle(&ipc.ClipControl{Kind: ipc.ClipPolicyKind, Policy: policy()})
	data := bytes.Repeat([]byte("ab"), 20000)
	m.handle(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 2, ClipKind: "file", Items: []ipc.ClipItem{{Size: int64(len(data)), Name: "../x"}}})
	for off := 0; off < len(data); off += ipc.MaxClipChunk {
		m.data(&ipc.ClipData{ID: 2, Offset: uint64(off), Data: data[off:min(off+ipc.MaxClipChunk, len(data))]})
	}
	m.handle(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: 2})
	ms := r.take()
	eqs(t, kinds(ms), "clip_accept  ", "clip_done  ", "clip_available  file")
	if n := ms[1].(*ipc.ClipControl).Names; len(n) != 1 || n[0] != "_._x" {
		t.Fatalf("names %q", n)
	}
	m.handle(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 3, ClipKind: "text"})
	m.handle(&ipc.ClipControl{Kind: ipc.ClipFetch, ID: 4, ClipKind: "file"})
	m.handle(&ipc.ClipControl{Kind: ipc.ClipAccept, ID: 4})
	deadline := time.Now().Add(5 * time.Second)
	var got []byte
	var ctl []string
	for time.Now().Before(deadline) {
		for _, x := range r.take() {
			if d, ok := x.(*ipc.ClipData); ok {
				got = append(got, d.Data...)
			} else {
				ctl = append(ctl, kinds([]ipc.Message{x})...)
			}
		}
		if len(ctl) > 0 && ctl[len(ctl)-1] == "clip_end  " {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	eqs(t, ctl, "clip_reject empty ", "clip_offer  file", "clip_end  ")
	if !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}
	m.handle(&ipc.ClipControl{Kind: ipc.ClipDone, ID: 4})
	// Gaps abort
	m.handle(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: 5, ClipKind: "text", Items: []ipc.ClipItem{{Size: 4}}})
	m.data(&ipc.ClipData{ID: 5, Offset: 1, Data: []byte("x")})
	eqs(t, kinds(r.take()), "clip_accept  ", "clip_abort error ")
}
