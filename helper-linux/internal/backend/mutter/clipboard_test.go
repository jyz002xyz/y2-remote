package mutter

import (
	"context"
	"errors"
	"os"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// MarkerMIMEForTest is the marker type as it appears in owner changes
const MarkerMIMEForTest = backend.MarkerMIME

func TestParseOwnerChanged(t *testing.T) {
	own, mimes := ParseOwnerChanged(map[string]dbus.Variant{
		"session-is-owner": dbus.MakeVariant(true), "mime-types": dbus.MakeVariant([]string{"text/plain"})})
	if !own || mimes != nil {
		t.Fatalf("own %v %v", own, mimes)
	}
	own, mimes = ParseOwnerChanged(map[string]dbus.Variant{
		"session-is-owner": dbus.MakeVariant(false), "mime-types": dbus.MakeVariant([]string{"image/png", "text/plain"})})
	if own || !slices.Equal(mimes, []string{"image/png", "text/plain"}) {
		t.Fatalf("foreign %v %v", own, mimes)
	}
	// Mutter 50 wraps the array in a struct ("(as)"); godbus decodes it as []any holding the []string
	own, mimes = ParseOwnerChanged(map[string]dbus.Variant{
		"session-is-owner": dbus.MakeVariant(false),
		"mime-types":       dbus.MakeVariantWithSignature([]any{[]string{"text/plain", MarkerMIMEForTest}}, dbus.ParseSignatureMust("(as)"))})
	if own || !slices.Equal(mimes, []string{"text/plain", MarkerMIMEForTest}) {
		t.Fatalf("struct form %v %v", own, mimes)
	}
	if own, mimes = ParseOwnerChanged(map[string]dbus.Variant{"mime-types": dbus.MakeVariant([]any{42})}); own || mimes != nil {
		t.Fatalf("bad struct %v %v", own, mimes)
	}
	if own, mimes = ParseOwnerChanged(map[string]dbus.Variant{"mime-types": dbus.MakeVariant(42)}); own || mimes != nil {
		t.Fatalf("bad types %v %v", own, mimes)
	}
}

// Everything y2-remote offers carries the marker type
func TestMarkerAndMimeList(t *testing.T) {
	c := WithMarker(backend.TextContent("x", false))
	if string(c.Types[backend.MarkerMIME]) != "1" || string(c.Types[clipshare.MIMESecret]) != "secret" {
		t.Fatal("no marker")
	}
	want := append(slices.Clone(backend.TextMIMEs), backend.MarkerMIME, clipshare.MIMESecret)
	if got := MimeList(c); !slices.Equal(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	img := WithMarker(backend.ClipContent{Types: map[string][]byte{"image/png": {1}}, Shared: true})
	if got := MimeList(img); !slices.Equal(got, []string{backend.MarkerMIME, "image/png", clipshare.MIMESecret}) || !img.Shared {
		t.Fatalf("image %v", got)
	}
	// The marker alone does not count as content
	if !WithMarker(backend.TextContent("", false)).Empty() {
		t.Fatal("cleared content is not empty")
	}
}

// Content read while the owner changed is dropped: the watcher still knows the types of the owner before
func TestReadWhileOwnerChanges(t *testing.T) {
	s := &session{changeCh: make(chan struct{}, 1)}
	var got [][]string
	s.watch = func(_ bool, mimes []string) { got = append(got, mimes) }
	ok := func() ([]byte, error) { return []byte("x"), nil }

	if b, err := s.readCurrent(ok); err != nil || string(b) != "x" {
		t.Fatalf("no change: %q %v", b, err)
	}
	b, err := s.readCurrent(func() ([]byte, error) {
		s.ownerChanged(false, []string{clipshare.MIMESecret})
		return []byte("hunter2"), nil
	})
	if !errors.Is(err, errOwnerChanged) || b != nil {
		t.Fatalf("changed while reading: %q %v", b, err)
	}
	if _, err := s.readCurrent(func() ([]byte, error) { t.Fatal("read before the watcher knows"); return nil, nil }); !errors.Is(err, errOwnerChanged) {
		t.Fatalf("changed before reading: %v", err)
	}

	// However many changes wait, the watcher gets the latest one, and reading works again
	for range 200 {
		s.ownerChanged(false, []string{"text/plain"})
	}
	s.ownerChanged(false, []string{"last"})
	close(s.changeCh)
	s.deliverOwner()
	if len(got) != 1 || !slices.Equal(got[0], []string{"last"}) {
		t.Fatalf("delivered %v", got)
	}
	if _, err := s.readCurrent(ok); err != nil {
		t.Fatal(err)
	}

	// A change that was already handed to the watcher during the read counts too
	b, err = s.readCurrent(func() ([]byte, error) {
		s.changeCh = make(chan struct{}, 1)
		s.ownerChanged(false, []string{clipshare.MIMESecret})
		close(s.changeCh)
		s.deliverOwner()
		return []byte("hunter2"), nil
	})
	if !errors.Is(err, errOwnerChanged) || b != nil {
		t.Fatalf("changed and delivered while reading: %q %v", b, err)
	}
}

// D12: clear only y2-remote's own content while it is still the owner
func TestNeedClear(t *testing.T) {
	text := WithMarker(backend.TextContent("x", false))
	shared := WithMarker(backend.TextContent("x", true))
	empty := WithMarker(backend.TextContent("", false))
	for _, c := range []struct {
		owner bool
		c     backend.ClipContent
		all   bool
		want  bool
	}{
		{true, text, true, true}, {true, text, false, true}, {true, shared, true, true}, {true, shared, false, false},
		{false, text, true, false}, {false, shared, true, false}, {true, empty, true, false},
		{true, backend.ClipContent{}, true, false},
	} {
		if got := NeedClear(c.owner, c.c, c.all); got != c.want {
			t.Errorf("NeedClear(%v, shared=%v, %v) = %v, want %v", c.owner, c.c.Shared, c.all, got, c.want)
		}
	}
}

func pipe(t *testing.T) (int, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	fd, err := dupFD(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return fd, w
}

func dupFD(f *os.File) (int, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var fd int
	var derr error
	if err := raw.Control(func(u uintptr) { fd, derr = syscall.Dup(int(u)) }); err != nil {
		return 0, err
	}
	return fd, derr
}

func TestReadLimited(t *testing.T) {
	fd, w := pipe(t)
	go func(w *os.File) { w.Write([]byte("hello")); w.Close() }(w)
	b, err := ReadLimited(context.Background(), fd, 5)
	if err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
	// One byte over the limit
	fd, w = pipe(t)
	go func(w *os.File) { w.Write([]byte("hello!")); w.Close() }(w)
	if _, err := ReadLimited(context.Background(), fd, 5); !errors.Is(err, backend.ErrTooLarge) {
		t.Fatalf("err %v", err)
	}
	// An owner that never finishes: the context ends the read
	fd, w = pipe(t)
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := ReadLimited(ctx, fd, 5); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}
