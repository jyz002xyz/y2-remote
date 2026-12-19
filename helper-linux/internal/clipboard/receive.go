package clipboard

import (
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// incoming is a transfer from the client to the host.
type incoming struct {
	id    uint32
	kind  string
	items []ipc.ClipItem
	cur   int   // current item
	off   int64 // bytes received of the current item
	last  time.Time

	buf []byte // text and image content

	dir   *safefile.ReceiveDir
	file  *os.File // partial file of the current item
	tmps  []string // partial file names, per item (empty until created)
	saved []string // names already committed (removed again if the transfer fails)
}

// offer handles clip_offer (client -> host).
func (m *Manager) offer(c *ipc.ClipControl) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.checkNewLocked(true, c.ClipKind); r != "" {
		m.reject(c.ID, r)
		return
	}
	if r := m.policy.CheckItems(c.ClipKind, c.Items); r != "" {
		m.reject(c.ID, r)
		return
	}
	if m.in != nil {
		m.reject(c.ID, "busy")
		return
	}
	in := &incoming{id: c.ID, kind: c.ClipKind, items: append([]ipc.ClipItem(nil), c.Items...), last: m.now()}
	if c.ClipKind == ipc.ClipFile {
		d, err := safefile.OpenReceiveDir(m.Dir)
		if err != nil {
			m.Log.Warn("cannot use the folder for files from the client", "dir", m.Dir, "err", err)
			m.reject(c.ID, "disabled")
			return
		}
		var total uint64
		for _, it := range c.Items {
			total += uint64(it.Size)
		}
		free, err := m.freeSpace(d)
		if err != nil || free < total || free-total < m.minFree() {
			d.Close()
			m.reject(c.ID, "no_space")
			return
		}
		if err := d.RemovePartials(); err != nil {
			m.Log.Debug("cannot remove partial files left behind", "err", err)
		}
		in.dir = d
		in.tmps = make([]string, len(c.Items))
	} else {
		in.buf = make([]byte, 0, c.Items[0].Size)
	}
	m.in = in
	m.send(&ipc.ClipControl{Kind: ipc.ClipAccept, ID: c.ID})
}

func (m *Manager) freeSpace(d *safefile.ReceiveDir) (uint64, error) {
	if m.Free != nil {
		return m.Free(d)
	}
	return d.Free()
}

// HandleData handles a chunk (CLIP_DATA) of the transfer from the client. Chunks must come item by item with
// contiguous offsets from 0 and never past the announced size; anything else aborts the transfer.
func (m *Manager) HandleData(d *ipc.ClipData) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.in
	if in == nil || in.id != d.ID {
		return // late chunks of an aborted transfer
	}
	item := int(d.Item)
	if item < in.cur || item >= len(in.items) {
		m.abortInLocked("error", true)
		return
	}
	for item > in.cur {
		if in.off != in.items[in.cur].Size || !m.finishItemLocked() {
			m.abortInLocked("error", true)
			return
		}
	}
	size := in.items[in.cur].Size
	if d.Offset != uint64(in.off) {
		m.abortInLocked("error", true)
		return
	}
	if in.off+int64(len(d.Data)) > size {
		m.abortInLocked("too_large", true)
		return
	}
	if in.dir == nil {
		in.buf = append(in.buf, d.Data...)
	} else {
		if in.file == nil && !m.openItemLocked() {
			m.abortInLocked("error", true)
			return
		}
		if _, err := in.file.Write(d.Data); err != nil {
			m.Log.Warn("cannot write a file received from the client", "err", errText(err))
			m.abortInLocked("error", true)
			return
		}
	}
	in.off += int64(len(d.Data))
	in.last = m.now()
}

// errText returns the error without file names (only the system error).
func errText(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Op + ": " + pe.Err.Error()
	}
	return "error"
}

// openItemLocked creates the partial file of the current item.
func (m *Manager) openItemLocked() bool {
	in := m.in
	f, tmp, err := in.dir.CreatePartial()
	if err != nil {
		m.Log.Warn("cannot create a file for receiving from the client", "err", errText(err))
		return false
	}
	in.file, in.tmps[in.cur] = f, tmp
	return true
}

// finishItemLocked completes the current item (a file item is synced and closed; an empty file is created) and moves
// to the next one.
func (m *Manager) finishItemLocked() bool {
	in := m.in
	if in.dir != nil {
		if in.file == nil && !m.openItemLocked() {
			return false
		}
		err := in.file.Sync()
		if cerr := in.file.Close(); err == nil {
			err = cerr
		}
		in.file = nil
		if err != nil {
			m.Log.Warn("cannot save a file received from the client", "err", errText(err))
			return false
		}
	}
	in.cur++
	in.off = 0
	return true
}

// end handles clip_end: checks that everything arrived, checks the content and commits it.
func (m *Manager) end(id uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	in := m.in
	if in == nil || in.id != id {
		return
	}
	for in.cur < len(in.items) {
		if in.off != in.items[in.cur].Size || !m.finishItemLocked() {
			m.abortInLocked("error", true)
			return
		}
	}
	var content backend.ClipContent
	var names []string
	switch in.kind {
	case ipc.ClipText:
		if !utf8.Valid(in.buf) {
			m.abortInLocked("error", true)
			return
		}
		content = backend.TextContent(string(in.buf), true)
	case ipc.ClipImage:
		if !ValidPNG(in.buf) {
			m.abortInLocked("error", true)
			return
		}
		content = backend.ClipContent{Types: map[string][]byte{MIMEPNG: in.buf}, Shared: true}
	case ipc.ClipFile:
		var paths []string
		for i, it := range in.items {
			name, err := in.dir.Commit(in.tmps[i], safefile.SanitizeName(it.Name))
			if err != nil {
				m.Log.Warn("cannot save a file received from the client", "err", errText(err))
				m.abortInLocked("error", true)
				return
			}
			in.tmps[i] = ""
			in.saved = append(in.saved, name)
			names = append(names, name)
			paths = append(paths, filepath.Join(in.dir.Path(), name))
		}
		content = backend.ClipContent{Types: FileListContent(paths), Shared: true}
	}
	if _, err := m.Host.SetClipboard(content); err != nil {
		m.Log.Warn("cannot put content from the client on the host clipboard", "err", err)
		m.abortInLocked("error", true)
		return
	}
	in.saved = nil // committed: kept
	in.buf = nil   // now owned by the clipboard content (not cleared)
	m.closeInLocked()
	m.send(&ipc.ClipControl{Kind: ipc.ClipDone, ID: id, Names: names})
}

// abortInLocked drops the incoming transfer, deleting partial and already saved files; with notify it sends
// clip_abort with reason.
func (m *Manager) abortInLocked(reason string, notify bool) {
	in := m.in
	if in == nil {
		return
	}
	if in.dir != nil {
		if in.file != nil {
			in.file.Close()
			in.file = nil
		}
		for _, t := range in.tmps {
			if t != "" {
				_ = in.dir.Remove(t)
			}
		}
		for _, n := range in.saved {
			_ = in.dir.Remove(n)
		}
	}
	m.closeInLocked()
	if notify {
		m.abortMsg(in.id, reason)
	}
}

func (m *Manager) closeInLocked() {
	in := m.in
	clear(in.buf)
	in.buf = nil
	if in.dir != nil {
		in.dir.Close()
	}
	m.in = nil
}
