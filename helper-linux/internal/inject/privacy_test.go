package inject

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// Text entered with the clipboard method does not stay in the clipboard
func TestPastedTextIsCleared(t *testing.T) {
	old := PastedTextKept
	PastedTextKept = 30 * time.Millisecond
	defer func() { PastedTextKept = old }()
	in, f := newInj(t)
	if err := in.Text("a"); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		in.pasteMu.Lock()
		left := f.clip
		in.pasteMu.Unlock()
		if left == "" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the text is still in the clipboard")
		}
	}
}

// Neither the summary nor a failure tells which or how many characters were held
func TestReleaseTellsNoCharacters(t *testing.T) {
	var out bytes.Buffer
	in, f := newInj(t)
	in.log = slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	for _, c := range []string{"KeyA", "KeyB", "Backquote"} {
		if err := in.Key(c, true); err != nil {
			t.Fatal(err)
		}
	}
	f.failKey = true
	if got := in.ReleaseAll(); strings.Count(got, "(") > 1 || strings.Contains(got, "Backquote") {
		t.Fatalf("summary %q", got)
	}
	if s := out.String(); !strings.Contains(s, "key release failed") || strings.Contains(s, "keycode") {
		t.Fatalf("log %q", s)
	}
}
