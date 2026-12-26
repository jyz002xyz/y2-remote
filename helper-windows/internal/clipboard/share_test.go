package clipboard

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc/clipshare"
)

// fakeAccess is a Windows clipboard in memory.
type fakeAccess struct {
	mu     sync.Mutex
	info   Info
	text   string
	png    []byte
	writes []string // "text:..." or "png:<len>"
	infos  int
}

func (f *fakeAccess) Info() (Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.infos++
	return f.info, nil
}
func (f *fakeAccess) ReadText(maxBytes int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.text) > maxBytes {
		return "", ErrTooLarge
	}
	return f.text, nil
}
func (f *fakeAccess) ReadPNG(maxBytes int) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.png) > maxBytes {
		return nil, ErrTooLarge
	}
	return slices.Clone(f.png), nil
}
func (f *fakeAccess) WriteSharedText(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, "text:"+s)
	return nil
}
func (f *fakeAccess) WriteSharedPNG(b []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes = append(f.writes, "png:"+strings.Repeat("x", len(b)))
	return nil
}

func TestDescribe(t *testing.T) {
	cases := []struct {
		info  Info
		own   bool
		mimes []string
	}{
		{Info{Own: true, Kinds: []string{KindText}}, true, nil},
		{Info{Secret: true, Kinds: []string{KindText}}, false, []string{clipshare.MIMESecret}},
		{Info{Kinds: []string{KindText, KindImage, KindFile}}, false, []string{MIMEText, MIMEPNG}},
		{Info{Kinds: []string{KindFile}}, false, []string{}}, // files are not shared yet
		{Info{}, false, []string{}},
	}
	for i, c := range cases {
		own, mimes := Describe(c.info)
		if own != c.own || !slices.Equal(mimes, c.mimes) || (!own && mimes == nil) {
			t.Errorf("case %d: got %v %#v, want %v %#v", i, own, mimes, c.own, c.mimes)
		}
	}
}

func TestShareReadWrite(t *testing.T) {
	a := &fakeAccess{text: "hello", png: []byte("png-bytes")}
	s := NewShare()
	if s.ClipboardEnabled() {
		t.Fatal("enabled before Start")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx, a)
	if !s.ClipboardEnabled() {
		t.Fatal("not enabled after Start")
	}
	if b, err := s.ReadClipboard(ctx, MIMEText, 10); err != nil || string(b) != "hello" {
		t.Fatalf("text %q %v", b, err)
	}
	if _, err := s.ReadClipboard(ctx, MIMEText, 3); !errors.Is(err, clipshare.ErrTooLarge) {
		t.Fatalf("too large text: %v", err)
	}
	if b, err := s.ReadClipboard(ctx, MIMEPNG, 100); err != nil || string(b) != "png-bytes" {
		t.Fatalf("png %q %v", b, err)
	}
	if _, err := s.ReadClipboard(ctx, MIMEPNG, 2); !errors.Is(err, clipshare.ErrTooLarge) {
		t.Fatalf("too large png: %v", err)
	}
	if _, err := s.ReadClipboard(ctx, "text/uri-list", 100); err == nil {
		t.Fatal("read an unsupported type")
	}
	if err := s.SetClipboard(clipshare.Content{Types: map[string][]byte{MIMEText: []byte("from client")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetClipboard(clipshare.Content{Types: map[string][]byte{MIMEPNG: []byte("abc")}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetClipboard(clipshare.Content{Types: map[string][]byte{"text/uri-list": []byte("file:///x")}}); err == nil {
		t.Fatal("file list accepted")
	}
	if !slices.Equal(a.writes, []string{"text:from client", "png:xxx"}) {
		t.Fatalf("writes %v", a.writes)
	}
}

// Changes are reported in order from one goroutine, only while watched; what was copied before Watch is not reported
func TestShareWatch(t *testing.T) {
	a := &fakeAccess{info: Info{Kinds: []string{KindText}}}
	s := NewShare()
	s.Changed() // before Start: must not block or panic
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx, a)
	got := make(chan []string, 16)
	s.Watch(func(own bool, mimes []string) {
		if own {
			mimes = []string{"own"}
		}
		got <- mimes
	})
	wait := func() []string {
		t.Helper()
		select {
		case m := <-got:
			return m
		case <-time.After(2 * time.Second):
			t.Fatal("no report")
		}
		return nil
	}
	select {
	case m := <-got:
		t.Fatalf("reported what was there before: %v", m)
	case <-time.After(50 * time.Millisecond):
	}
	s.Changed()
	if m := wait(); !slices.Equal(m, []string{MIMEText}) {
		t.Fatalf("first report %v", m)
	}
	a.mu.Lock()
	a.info = Info{Own: true}
	a.mu.Unlock()
	for range 5 {
		s.Changed()
	}
	if m := wait(); !slices.Equal(m, []string{"own"}) {
		t.Fatalf("after own write %v", m)
	}
	s.Watch(nil)
	time.Sleep(20 * time.Millisecond)
	for len(got) > 0 { // reports of the burst above (at most one more)
		<-got
	}
	s.Changed()
	select {
	case m := <-got:
		t.Fatalf("reported after Watch(nil): %v", m)
	case <-time.After(50 * time.Millisecond):
	}
}
