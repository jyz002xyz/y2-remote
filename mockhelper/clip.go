package main

import (
	"sync"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// mockClipMax limits what the mock keeps in memory per transfer (it never writes to disk).
const mockClipMax = 64 << 20

// mockClip implements the helper side of clipboard sharing in memory (docs/CLIPBOARD.md): content received from the
// client becomes the mock host clipboard and is announced back with clip_available, so that an end-to-end test can
// do client -> host -> client round trips. Nothing about the content is printed or logged.
type mockClip struct {
	send func(ipc.Message) error

	mu     sync.Mutex
	policy *ipc.ClipPolicy
	in     *mockTransfer // client -> host
	out    uint32        // id of the host -> client transfer (0: none)
	host   *mockTransfer // the mock host clipboard (complete content)
}

// mockTransfer is content in memory: the kind, the items and their data.
type mockTransfer struct {
	id    uint32
	kind  string
	items []ipc.ClipItem
	data  [][]byte
	cur   int
}

func newMockClip(send func(ipc.Message) error) *mockClip { return &mockClip{send: send} }

func (m *mockClip) reply(kind string, id uint32, reason string) {
	_ = m.send(&ipc.ClipControl{Kind: kind, ID: id, Reason: reason})
}

func (m *mockClip) handle(c *ipc.ClipControl) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch c.Kind {
	case ipc.ClipPolicyKind:
		p := *c.Policy
		m.policy = &p
	case ipc.ClipOffer:
		var total int64
		for _, it := range c.Items {
			total += it.Size
		}
		switch {
		case m.policy == nil || !m.policy.Allows(true, c.ClipKind):
			m.reply(ipc.ClipReject, c.ID, "disabled")
		case m.policy.CheckItems(c.ClipKind, c.Items) != "" || total > mockClipMax:
			m.reply(ipc.ClipReject, c.ID, "too_large")
		case m.in != nil:
			m.reply(ipc.ClipReject, c.ID, "busy")
		default:
			m.in = &mockTransfer{id: c.ID, kind: c.ClipKind, items: append([]ipc.ClipItem(nil), c.Items...),
				data: make([][]byte, len(c.Items))}
			m.reply(ipc.ClipAccept, c.ID, "")
		}
	case ipc.ClipEnd:
		in := m.in
		if in == nil || in.id != c.ID {
			return
		}
		m.in = nil
		for i, it := range in.items {
			if int64(len(in.data[i])) != it.Size {
				m.reply(ipc.ClipAbort, c.ID, "error")
				return
			}
		}
		if in.kind == ipc.ClipText && !utf8.Valid(in.data[0]) {
			m.reply(ipc.ClipAbort, c.ID, "error")
			return
		}
		var names []string
		if in.kind == ipc.ClipFile {
			for i := range in.items {
				in.items[i].Name = safefile.SanitizeName(in.items[i].Name)
				names = append(names, in.items[i].Name)
			}
		}
		m.host = in
		_ = m.send(&ipc.ClipControl{Kind: ipc.ClipDone, ID: c.ID, Names: names})
		// The real helper does not announce its own writes; the mock announces them so that round trips can be
		// tested
		if m.policy.Allows(false, in.kind) {
			_ = m.send(&ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: in.kind, Items: append([]ipc.ClipItem(nil), in.items...)})
		} else {
			_ = m.send(&ipc.ClipControl{Kind: ipc.ClipAvailable})
		}
	case ipc.ClipAbort:
		if m.in != nil && m.in.id == c.ID {
			m.in = nil
		}
		if m.out == c.ID {
			m.out = 0
		}
	case ipc.ClipFetch:
		switch {
		case m.policy == nil || !m.policy.Allows(false, c.ClipKind):
			m.reply(ipc.ClipReject, c.ID, "disabled")
		case m.out != 0:
			m.reply(ipc.ClipReject, c.ID, "busy")
		case m.host == nil || m.host.kind != c.ClipKind:
			m.reply(ipc.ClipReject, c.ID, "empty")
		case m.policy.CheckItems(m.host.kind, m.host.items) != "":
			m.reply(ipc.ClipReject, c.ID, "too_large")
		default:
			m.out = c.ID
			_ = m.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: c.ID, ClipKind: m.host.kind,
				Items: append([]ipc.ClipItem(nil), m.host.items...)})
		}
	case ipc.ClipAccept:
		if m.out == c.ID && m.host != nil {
			go m.sendContent(c.ID, m.host)
		}
	case ipc.ClipDone, ipc.ClipReject:
		if m.out == c.ID {
			m.out = 0
		}
	}
}

// sendContent sends the host content as chunks, then clip_end (stopping if the transfer was aborted).
func (m *mockClip) sendContent(id uint32, t *mockTransfer) {
	for i, b := range t.data {
		for off := 0; off < len(b); off += ipc.MaxClipChunk {
			m.mu.Lock()
			live := m.out == id
			m.mu.Unlock()
			if !live {
				return
			}
			end := min(off+ipc.MaxClipChunk, len(b))
			if err := m.send(&ipc.ClipData{ID: id, Item: uint16(i), Offset: uint64(off), Data: b[off:end]}); err != nil {
				return
			}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == id {
		_ = m.send(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: id})
	}
}

// data handles a chunk from the client: in order, contiguous, never past the announced size.
func (m *mockClip) data(d *ipc.ClipData) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.in
	if in == nil || in.id != d.ID {
		return
	}
	item := int(d.Item)
	ok := item < len(in.items) && item >= in.cur
	for ok && item > in.cur {
		ok = int64(len(in.data[in.cur])) == in.items[in.cur].Size
		in.cur++
	}
	switch {
	case !ok || d.Offset != uint64(len(in.data[item])):
		m.in = nil
		m.reply(ipc.ClipAbort, d.ID, "error")
	case int64(len(in.data[item])+len(d.Data)) > in.items[item].Size:
		m.in = nil
		m.reply(ipc.ClipAbort, d.ID, "too_large")
	default:
		in.data[item] = append(in.data[item], d.Data...)
	}
}
