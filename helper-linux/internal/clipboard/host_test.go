package clipboard

import (
	"context"
	"errors"
	"testing"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

type fakeSession struct {
	set []backend.ClipContent
}

func (f *fakeSession) ClipboardEnabled() bool { return true }
func (f *fakeSession) SetClipboard(c backend.ClipContent) (<-chan struct{}, error) {
	f.set = append(f.set, c)
	return nil, nil
}
func (f *fakeSession) ReadClipboard(context.Context, string, int64) ([]byte, error) {
	return nil, backend.ErrTooLarge
}

// Content from clipboard sharing is marked shared (committed text puts it back), and the backend's "too large" is
// the error clipshare recognizes
func TestHost(t *testing.T) {
	s := &fakeSession{}
	h := Host{Session: s}
	if err := h.SetClipboard(clipshare.Content{Types: map[string][]byte{"text/plain": []byte("x")}}); err != nil {
		t.Fatal(err)
	}
	if len(s.set) != 1 || !s.set[0].Shared || string(s.set[0].Types["text/plain"]) != "x" {
		t.Fatalf("set %+v", s.set)
	}
	if _, err := h.ReadClipboard(context.Background(), "text/plain", 1); !errors.Is(err, clipshare.ErrTooLarge) {
		t.Fatalf("read: %v", err)
	}
}
