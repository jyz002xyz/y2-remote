// Package clipshare implements the helper's side of clipboard sharing (docs/CLIPBOARD.md), shared by the Linux and
// Windows helpers: receiving content from the client (text, PNG images, files saved under ~/Downloads/y2-remote) and
// putting it on the host clipboard, and announcing and sending the host clipboard's content to the client.
//
// The host clipboard is described with MIME types (the Linux names); other hosts translate their formats to these
// types (Host). Files are supported only on Unix (receiving needs safefile.ReceiveDir); elsewhere file transfers are
// refused.
//
// The helper enforces the effective policy it receives from the gateway again (defence in depth), refuses and aborts
// everything while the host is locked or the lock state is unknown, and pauses (refuses new transfers, announces
// nothing) in the other secure input scenes. Nothing about the content (contents, sizes, names, kinds) is logged.
package clipshare

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// StallTimeout is how long a transfer may make no progress before it is aborted with "timeout".
const StallTimeout = 30 * time.Second

// MinFree is the free space that must remain on the destination file system after receiving files.
const MinFree = 1 << 30

// ErrTooLarge means clipboard content was larger than the limit (returned by Host.ReadClipboard).
var ErrTooLarge = errors.New("clipboard content is larger than the limit")

// Content is content put on the host clipboard: MIME types and their bytes (the same bytes may be shared by several
// types). Content from clipboard sharing is always marked shared by the host.
type Content struct {
	Types map[string][]byte
}

// Host is the host clipboard.
type Host interface {
	ClipboardEnabled() bool
	// SetClipboard puts content from the client on the host clipboard.
	SetClipboard(c Content) error
	// ReadClipboard reads the current content of type mime of another clipboard owner. More than limit bytes is
	// ErrTooLarge.
	ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error)
}

// ReceiveDir is the folder files from the client are saved in (safefile.ReceiveDir on Unix).
type ReceiveDir interface {
	Path() string
	Close() error
	CreatePartial() (*os.File, string, error)
	Commit(tmp, name string) (string, error)
	Remove(name string) error
	RemovePartials() error
	Free() (uint64, error)
}

// DefaultTextTypes are the types text from the client is offered under when Manager.TextTypes is nil.
var DefaultTextTypes = []string{"text/plain;charset=utf-8"}

// Manager holds the clipboard sharing state of one screen sharing period. Its methods may be called from several
// goroutines.
type Manager struct {
	Host Host
	// Send sends a CLIP_CONTROL or CLIP_DATA message to the gateway (must be safe for concurrent use).
	Send func(ipc.Message) error
	// Dir is the directory files from the client are saved in (D14: ~/Downloads/y2-remote).
	Dir string
	Log *slog.Logger
	// TextTypes are the types text from the client is offered under (nil: DefaultTextTypes).
	TextTypes []string
	// Now and Sleep are the clock (tests replace them). nil means the real clock.
	Now   func() time.Time
	Sleep func(time.Duration)
	// MinFree overrides MinFree when non-zero (tests).
	MinFree uint64
	// Free overrides the free space check when non-nil (tests).
	Free func(ReceiveDir) (uint64, error)

	mu      sync.Mutex
	policy  *ipc.ClipPolicy
	owed    bool // the content has to be announced when paused ends: it is new, or it was locked
	paused  bool // secure input scene: refuse new transfers, announce nothing
	locked  bool // locked or lock state unknown: also abort running transfers
	closed  bool
	in      *incoming
	out     *outgoing
	snap    *snapshot
	foreign []string // MIME types of the current owner if it is another application (nil if y2-remote owns it)
	gen     uint64   // incremented on every owner change and state change that invalidates a snapshot
	wg      sync.WaitGroup

	owners   atomic.Int32    // OwnerChanged calls that have not taken mu yet: what is being read may be another owner's
	readCtx  context.Context // for reading the host clipboard; ended by Close (made by the first read)
	stopRead context.CancelFunc
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) sleep(d time.Duration) {
	if m.Sleep != nil {
		m.Sleep(d)
		return
	}
	time.Sleep(d)
}

func (m *Manager) minFree() uint64 {
	if m.MinFree != 0 {
		return m.MinFree
	}
	return MinFree
}

func (m *Manager) send(msg ipc.Message) {
	if err := m.Send(msg); err != nil {
		m.Log.Debug("cannot send a clipboard message", "err", err)
	}
}

func (m *Manager) reject(id uint32, reason string) {
	m.send(&ipc.ClipControl{Kind: ipc.ClipReject, ID: id, Reason: reason})
}

func (m *Manager) abortMsg(id uint32, reason string) {
	m.send(&ipc.ClipControl{Kind: ipc.ClipAbort, ID: id, Reason: reason})
}

// SetPolicy sets the effective policy (CLIP_CONTROL clip_policy). Running transfers whose kind is no longer allowed
// are aborted, and the host content is announced again under the new policy.
func (m *Manager) SetPolicy(p *ipc.ClipPolicy) {
	cp := *p
	cp.ToHost, cp.ToClient = slices.Clone(p.ToHost), slices.Clone(p.ToClient)
	m.mu.Lock()
	m.policy = &cp
	if m.in != nil && !cp.Allows(true, m.in.kind) {
		m.abortInLocked("canceled", true)
	}
	if m.out != nil && !cp.Allows(false, m.out.kind) {
		m.abortOutLocked("canceled", true)
	}
	m.mu.Unlock()
	m.refresh()
}

// SetScene tells the manager about the secure input scene: paused (any secure scene: no new transfers, no
// announcements) and locked (locked or lock state unknown: running transfers are aborted with "locked" too).
//
// Leaving a password field does not announce the same content again: a device that copies by itself would then overwrite
// what was copied there meanwhile.
func (m *Manager) SetScene(paused, locked bool) {
	paused = paused || locked
	m.mu.Lock()
	was := m.paused
	m.paused, m.locked = paused, locked
	if locked {
		if m.in != nil {
			m.abortInLocked("locked", true)
		}
		if m.out != nil {
			m.abortOutLocked("locked", true)
		}
		m.gen++
		m.dropSnapLocked()
		m.owed = true
	}
	announce := was && !paused && m.owed
	if announce {
		m.owed = false
	}
	m.mu.Unlock()
	if announce {
		m.refresh()
	}
}

// OwnerChanged is called when the host clipboard owner changes (own: y2-remote wrote it; mimes: the types another
// owner offers). Content of another
// owner is read and announced; y2-remote's own writes are not announced.
func (m *Manager) OwnerChanged(own bool, mimes []string) {
	m.owners.Add(1) // seen at once, also while another goroutine holds mu (snapshotAndAnnounce)
	m.mu.Lock()
	m.owners.Add(-1)
	m.gen++
	m.dropSnapLocked()
	if own {
		m.foreign = nil
	} else {
		m.foreign = slices.Clone(mimes)
		if m.foreign == nil {
			m.foreign = []string{}
		}
	}
	m.owed = m.paused
	gen, ok := m.gen, m.canAnnounceLocked()
	m.mu.Unlock()
	if !own && ok {
		m.snapshotAndAnnounce(gen, mimes)
	}
}

// refresh reads and announces the current foreign content again (after unlocking or a policy change), in the
// background.
func (m *Manager) refresh() {
	m.mu.Lock()
	m.gen++
	m.dropSnapLocked()
	m.owed = m.owed || m.paused
	mimes, gen, ok := m.foreign, m.gen, m.canAnnounceLocked() && m.foreign != nil
	m.mu.Unlock()
	if !ok {
		return
	}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.snapshotAndAnnounce(gen, mimes)
	}()
}

// Wait waits for background reads to finish (tests).
func (m *Manager) Wait() { m.wg.Wait() }

func (m *Manager) canAnnounceLocked() bool {
	return !m.closed && !m.paused && m.policy != nil && len(m.policy.ToClient) > 0 && m.Host.ClipboardEnabled()
}

// HandleControl handles a CLIP_CONTROL message from the gateway.
func (m *Manager) HandleControl(c *ipc.ClipControl) {
	switch c.Kind {
	case ipc.ClipPolicyKind:
		m.SetPolicy(c.Policy)
	case ipc.ClipOffer:
		m.offer(c)
	case ipc.ClipEnd:
		m.end(c.ID)
	case ipc.ClipFetch:
		m.fetch(c)
	case ipc.ClipAccept:
		m.accepted(c.ID)
	case ipc.ClipDone, ipc.ClipReject:
		m.mu.Lock()
		if m.out != nil && m.out.id == c.ID {
			m.finishOutLocked()
		}
		m.mu.Unlock()
	case ipc.ClipAbort:
		m.mu.Lock()
		if m.in != nil && m.in.id == c.ID {
			m.abortInLocked(c.Reason, false)
		}
		if m.out != nil && m.out.id == c.ID {
			m.abortOutLocked(c.Reason, false)
		}
		m.mu.Unlock()
	}
}

// Tick aborts transfers that made no progress for StallTimeout (called periodically).
func (m *Manager) Tick() {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.in != nil && now.Sub(m.in.last) > StallTimeout {
		m.abortInLocked("timeout", true)
	}
	if m.out != nil && now.Sub(m.out.lastProgress()) > StallTimeout {
		m.abortOutLocked("timeout", true)
	}
}

// Close ends clipboard sharing for this screen sharing period: running transfers are dropped (partial files deleted)
// and the snapshot is released. Nothing is sent. A read of the host clipboard is given up, so that an application that
// does not answer does not delay what comes next (clearing the clipboard).
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	if m.stopRead != nil {
		m.stopRead()
	}
	if m.in != nil {
		m.abortInLocked("canceled", false)
	}
	if m.out != nil {
		m.abortOutLocked("canceled", false)
	}
	m.gen++
	m.dropSnapLocked()
	m.mu.Unlock()
	m.wg.Wait()
}

// checkNewLocked returns the rejection reason for a new transfer in a direction, or "".
func (m *Manager) checkNewLocked(toHost bool, kind string) string {
	switch {
	case m.closed || m.policy == nil || !m.Host.ClipboardEnabled():
		return "disabled"
	case m.locked || m.paused:
		return "locked"
	case !m.policy.Allows(toHost, kind):
		return "disabled"
	}
	return ""
}

// closeFiles closes files, ignoring errors.
func closeFiles(fs []*os.File) {
	for _, f := range fs {
		if f != nil {
			f.Close()
		}
	}
}
