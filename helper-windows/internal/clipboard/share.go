package clipboard

import (
	"context"
	"errors"
	"sync"

	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// MIME types the Windows formats are described with in clipboard sharing (ipc/clipshare uses the Linux names).
// Files (CF_HDROP) are not shared yet, so they are never described.
const (
	MIMEText = "text/plain;charset=utf-8" // CF_UNICODETEXT
	MIMEPNG  = clipshare.MIMEPNG          // the registered "PNG" format
)

// Access is the clipboard access clipboard sharing needs (Win32 on Windows; a fake in the tests).
type Access interface {
	Info() (Info, error)
	ReadText(maxBytes int) (string, error)
	ReadPNG(maxBytes int) ([]byte, error)
	WriteSharedText(s string) error
	WriteSharedPNG(png []byte) error
}

// errNotShared means the content type cannot be put on the Windows clipboard by clipboard sharing (files).
var errNotShared = errors.New("this kind of content is not shared on Windows yet")

// Share is the Windows clipboard as the host clipboard of clipboard sharing (clipshare.Host), and the source of its
// owner changes. Changes are reported from one goroutine, in order; a burst of changes is reported once with the
// state after it (the clipboard is read again for each report).
type Share struct {
	kick chan struct{}

	mu sync.Mutex
	a  Access
	fn func(own bool, mimes []string)
}

// NewShare returns a Share without clipboard access yet (Changed may be called before Start).
func NewShare() *Share { return &Share{kick: make(chan struct{}, 1)} }

// Start sets the clipboard access and reports changes until ctx ends.
func (s *Share) Start(ctx context.Context, a Access) {
	s.mu.Lock()
	s.a = a
	s.mu.Unlock()
	go s.run(ctx)
}

// Changed tells Share that the clipboard changed. It never blocks (it is called on the clipboard thread).
func (s *Share) Changed() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Watch sets the function told about owner changes from now on (nil stops). What was copied before is not reported:
// connecting alone must not send it to the client.
func (s *Share) Watch(fn func(own bool, mimes []string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fn = fn
	select {
	case <-s.kick: // a change from before
	default:
	}
}

func (s *Share) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
		}
		s.mu.Lock()
		a, fn := s.a, s.fn
		s.mu.Unlock()
		if a == nil || fn == nil {
			continue
		}
		info, err := a.Info()
		if err != nil {
			// busy or failed: the content is not announced (a later change is reported again)
			continue
		}
		own, mimes := Describe(info)
		fn(own, mimes)
	}
}

// Describe turns the clipboard information into what clipboard sharing reads: whether y2-remote wrote the content, and
// the MIME types offered (content marked secret by its writer is described only by clipshare.MIMESecret, so that it
// is never read).
func Describe(info Info) (own bool, mimes []string) {
	if info.Own {
		return true, nil
	}
	mimes = []string{}
	if info.Secret {
		return false, append(mimes, clipshare.MIMESecret)
	}
	for _, k := range info.Kinds {
		switch k {
		case KindText:
			mimes = append(mimes, MIMEText)
		case KindImage:
			mimes = append(mimes, MIMEPNG)
		}
	}
	return false, mimes
}

func (s *Share) access() Access {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.a
}

// ClipboardEnabled reports whether the clipboard can be used.
func (s *Share) ClipboardEnabled() bool { return s.access() != nil }

// SetClipboard puts content from the client on the clipboard: PNG if offered, else text (files are refused).
func (s *Share) SetClipboard(c clipshare.Content) error {
	a := s.access()
	if a == nil {
		return errNotShared
	}
	if b, ok := c.Types[MIMEPNG]; ok {
		return a.WriteSharedPNG(b)
	}
	if b, ok := c.Types[MIMEText]; ok {
		return a.WriteSharedText(string(b))
	}
	return errNotShared
}

// ReadClipboard reads content of another owner as one of the MIME types Describe reports. Text is returned as UTF-8.
func (s *Share) ReadClipboard(_ context.Context, mime string, limit int64) ([]byte, error) {
	a := s.access()
	if a == nil {
		return nil, ErrNone
	}
	max := int(min(limit, 1<<31-1))
	switch mime {
	case MIMEText:
		t, err := a.ReadText(max)
		if err != nil {
			return nil, err
		}
		return []byte(t), nil
	case MIMEPNG:
		return a.ReadPNG(max)
	}
	return nil, ErrNone
}
