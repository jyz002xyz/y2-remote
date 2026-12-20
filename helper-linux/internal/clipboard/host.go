// Package clipboard connects the backend session's clipboard to clipboard sharing (ipc/clipshare, shared with the
// other helpers).
package clipboard

import (
	"context"
	"log/slog"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// Host is the backend session as the host clipboard of clipshare.
type Host struct {
	Session interface {
		ClipboardEnabled() bool
		SetClipboard(c backend.ClipContent) (<-chan struct{}, error)
		ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error)
	}
}

// ClipboardEnabled reports whether the session's clipboard can be used.
func (h Host) ClipboardEnabled() bool { return h.Session.ClipboardEnabled() }

// SetClipboard puts content from the client on the clipboard, marked as shared content (committed text pasted through
// the clipboard puts it back afterwards).
func (h Host) SetClipboard(c clipshare.Content) error {
	_, err := h.Session.SetClipboard(backend.ClipContent{Types: c.Types, Shared: true})
	return err
}

// ReadClipboard reads content of another clipboard owner (backend.ErrTooLarge is clipshare.ErrTooLarge).
func (h Host) ReadClipboard(ctx context.Context, mime string, limit int64) ([]byte, error) {
	return h.Session.ReadClipboard(ctx, mime, limit)
}

// NewManager returns the clipboard sharing state of one screen sharing period on the session.
func NewManager(sess backend.Session, send func(ipc.Message) error, dir string, log *slog.Logger) *clipshare.Manager {
	return &clipshare.Manager{Host: Host{Session: sess}, Send: send, Dir: dir, Log: log, TextTypes: backend.TextMIMEs}
}
