package clipboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// snapshot is the content of the host clipboard (another owner) taken when it changed.
type snapshot struct {
	kind     string // "" when nothing can be shared
	secret   bool   // marked secret by the source: never sent
	tooLarge bool   // over the policy's limit: announced as nothing, fetch is rejected with too_large
	items    []ipc.ClipItem
	data     []byte     // text and image
	files    []*os.File // files (opened regular files)
}

func (s *snapshot) release() {
	if s != nil {
		closeFiles(s.files)
		s.files = nil
	}
}

func (s *snapshot) announcement() *ipc.ClipControl {
	switch {
	case s.secret:
		return &ipc.ClipControl{Kind: ipc.ClipAvailable, Secret: true}
	case s.kind == "" || s.tooLarge:
		return &ipc.ClipControl{Kind: ipc.ClipAvailable}
	}
	return &ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: s.kind, Items: slices.Clone(s.items)}
}

func (m *Manager) dropSnapLocked() {
	m.snap.release()
	m.snap = nil
}

// snapshotAndAnnounce reads the content offered by another owner and announces it (clip_available), unless the
// state changed meanwhile (gen).
func (m *Manager) snapshotAndAnnounce(gen uint64, mimes []string) {
	m.mu.Lock()
	if m.policy == nil {
		m.mu.Unlock()
		return
	}
	pol := *m.policy
	m.mu.Unlock()
	s := m.takeSnapshot(&pol, mimes)
	m.mu.Lock()
	defer m.mu.Unlock()
	if gen != m.gen || !m.canAnnounceLocked() {
		s.release()
		return
	}
	m.snap = s
	m.send(s.announcement())
}

// naturalKind is the kind the offered types represent: files, then images, then text.
func naturalKind(mimes []string) string {
	has := func(t string) bool { return slices.Contains(mimes, t) }
	switch {
	case has(MIMEGnomeCopied) || has(MIMEURIList):
		return ipc.ClipFile
	case has(MIMEPNG):
		return ipc.ClipImage
	}
	for _, t := range append(slices.Clone(textReadOrder), "text/plain") {
		if has(t) {
			return ipc.ClipText
		}
	}
	return ""
}

// takeSnapshot reads the offered content of the kind the types represent, within the policy's limits.
func (m *Manager) takeSnapshot(pol *ipc.ClipPolicy, mimes []string) *snapshot {
	if slices.Contains(mimes, MIMESecret) {
		return &snapshot{secret: true}
	}
	kind := naturalKind(mimes)
	if kind == "" || !pol.Allows(false, kind) {
		return &snapshot{}
	}
	ctx := context.Background()
	read := func(order []string, limit int64) ([]byte, bool, bool) {
		for _, t := range order {
			if !slices.Contains(mimes, t) {
				continue
			}
			b, err := m.Host.ReadClipboard(ctx, t, limit)
			if errors.Is(err, backend.ErrTooLarge) {
				return nil, true, false
			}
			if err != nil {
				// The error is not logged: it may name the type (and so the kind of content)
				m.Log.Debug("cannot read the host clipboard")
				continue
			}
			return b, false, true
		}
		return nil, false, false
	}
	switch kind {
	case ipc.ClipText:
		b, big, ok := read(append(slices.Clone(textReadOrder), "text/plain"), pol.MaxText)
		if big {
			return &snapshot{kind: kind, tooLarge: true}
		}
		if !ok || len(b) == 0 || !utf8.Valid(b) {
			return &snapshot{}
		}
		return &snapshot{kind: kind, data: b, items: []ipc.ClipItem{{Size: int64(len(b))}}}
	case ipc.ClipImage:
		b, big, ok := read([]string{MIMEPNG}, pol.MaxImage)
		if big {
			return &snapshot{kind: kind, tooLarge: true}
		}
		if !ok || !ValidPNG(b) {
			return &snapshot{}
		}
		return &snapshot{kind: kind, data: b, items: []ipc.ClipItem{{Size: int64(len(b))}}}
	}
	var paths []string
	if b, _, ok := read([]string{MIMEGnomeCopied}, maxURIList); ok {
		paths = ParseFileList(b, true)
	}
	if len(paths) == 0 {
		if b, _, ok := read([]string{MIMEURIList}, maxURIList); ok {
			paths = ParseFileList(b, false)
		}
	}
	return openFiles(paths, pol)
}

// openFiles opens the regular files among paths within the policy's limits. Directories, special files, symbolic
// links and files over the limits are skipped (the client is told only about the files sent).
func openFiles(paths []string, pol *ipc.ClipPolicy) *snapshot {
	s := &snapshot{kind: ipc.ClipFile}
	var total int64
	for _, p := range paths {
		if len(s.files) >= pol.MaxFiles {
			break
		}
		f, fi, err := safefile.OpenRegular(p)
		if err != nil {
			continue
		}
		size := fi.Size()
		if size > pol.MaxFile || total+size > pol.MaxTotal {
			f.Close()
			continue
		}
		total += size
		s.files = append(s.files, f)
		s.items = append(s.items, ipc.ClipItem{Size: size, Name: safefile.SanitizeName(filepath.Base(p))})
	}
	if len(s.files) == 0 {
		return &snapshot{}
	}
	return s
}

// outgoing is a transfer from the host to the client.
type outgoing struct {
	id    uint32
	kind  string
	items []ipc.ClipItem
	data  []byte
	files []*os.File
	rate  int64

	state    int          // outWaitAccept, outSending, outWaitDone (guarded by Manager.mu)
	progress atomic.Int64 // time of the last progress (Unix nanoseconds)

	smu      sync.Mutex // guards canceled and serializes chunk sends with cancellation
	canceled bool
}

const (
	outWaitAccept = iota
	outSending
	outWaitDone
)

func (o *outgoing) lastProgress() time.Time { return time.Unix(0, o.progress.Load()) }

// fetch handles clip_fetch: offers the snapshot of the requested kind.
func (m *Manager) fetch(c *ipc.ClipControl) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.checkNewLocked(false, c.ClipKind); r != "" {
		m.reject(c.ID, r)
		return
	}
	if m.out != nil {
		m.reject(c.ID, "busy")
		return
	}
	s := m.snap
	switch {
	case s == nil:
		m.reject(c.ID, "empty")
		return
	case s.secret:
		m.reject(c.ID, "secret")
		return
	case s.kind != c.ClipKind:
		m.reject(c.ID, "empty")
		return
	case s.tooLarge || m.policy.CheckItems(s.kind, s.items) != "":
		m.reject(c.ID, "too_large")
		return
	}
	out := &outgoing{id: c.ID, kind: s.kind, items: slices.Clone(s.items), data: s.data, rate: m.policy.Rate}
	for _, f := range s.files {
		nf, err := dupFile(f)
		if err != nil {
			closeFiles(out.files)
			m.reject(c.ID, "empty")
			return
		}
		out.files = append(out.files, nf)
	}
	out.progress.Store(m.now().UnixNano())
	m.out = out
	m.send(&ipc.ClipControl{Kind: ipc.ClipOffer, ID: c.ID, ClipKind: out.kind, Items: slices.Clone(out.items)})
}

func dupFile(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// accepted handles clip_accept: starts sending the chunks.
func (m *Manager) accepted(id uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := m.out
	if out == nil || out.id != id || out.state != outWaitAccept {
		return
	}
	out.state = outSending
	out.progress.Store(m.now().UnixNano())
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.sendChunks(out)
	}()
}

// sendChunks sends the content item by item, paced at the policy's rate, then clip_end. A file that changed size
// while being read aborts the transfer.
func (m *Manager) sendChunks(out *outgoing) {
	start := m.now()
	var sent int64
	buf := make([]byte, ipc.MaxClipChunk)
	defer clear(buf)
	for i, it := range out.items {
		for off := int64(0); off < it.Size; {
			n := min(int64(ipc.MaxClipChunk), it.Size-off)
			var chunk []byte
			if out.files == nil {
				chunk = out.data[off : off+n]
			} else {
				k, err := out.files[i].ReadAt(buf[:n], off)
				if int64(k) != n {
					_ = err
					m.failOut(out)
					return
				}
				chunk = buf[:n]
			}
			if !m.sendChunk(out, &ipc.ClipData{ID: out.id, Item: uint16(i), Offset: uint64(off), Data: chunk}) {
				return
			}
			off += n
			sent += n
			now := m.now()
			out.progress.Store(now.UnixNano())
			if due := start.Add(time.Duration(float64(sent) / float64(out.rate) * float64(time.Second))); due.After(now) {
				m.sleep(due.Sub(now))
			}
		}
		if out.files != nil && grew(out.files[i], it.Size) {
			m.failOut(out)
			return
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out != out {
		return
	}
	out.state = outWaitDone
	out.progress.Store(m.now().UnixNano())
	m.send(&ipc.ClipControl{Kind: ipc.ClipEnd, ID: out.id})
}

// grew reports whether f is no longer size bytes long (it grew while being read, or its size changed).
func grew(f *os.File, size int64) bool {
	var b [1]byte
	if k, _ := f.ReadAt(b[:], size); k > 0 {
		return true
	}
	fi, err := f.Stat()
	return err != nil || fi.Size() != size
}

func (m *Manager) sendChunk(out *outgoing, d *ipc.ClipData) bool {
	out.smu.Lock()
	defer out.smu.Unlock()
	if out.canceled {
		return false
	}
	if err := m.Send(d); err != nil {
		m.Log.Debug("cannot send a clipboard chunk", "err", err)
		return false
	}
	return true
}

func (m *Manager) failOut(out *outgoing) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.out == out {
		m.abortOutLocked("error", true)
	}
}

// abortOutLocked stops the outgoing transfer; with notify it sends clip_abort with reason.
func (m *Manager) abortOutLocked(reason string, notify bool) {
	out := m.out
	m.finishOutLocked()
	if notify {
		m.abortMsg(out.id, reason)
	}
}

// finishOutLocked ends the outgoing transfer (done, rejected or aborted).
func (m *Manager) finishOutLocked() {
	out := m.out
	out.smu.Lock()
	out.canceled = true
	out.smu.Unlock()
	closeFiles(out.files)
	m.out = nil
}
