package server

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// A helper that keeps switching the method does not fill the audit log; the method itself is still followed
func TestTextMethodAuditLimited(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: slog.New(slog.DiscardHandler), audit: al, textMethodLog: newTextMethodLog()}
	methods := []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}
	for i := range 1000 {
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: methods[i%2], Methods: methods})
	}
	if got, _ := s.textMethodNow.Load().(string); got != methods[1] {
		t.Errorf("textMethodNow %q", got)
	}
	al.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(b), "\n"); n < 30 || n > 32 {
		t.Errorf("%d lines", n)
	}
}

// Switches of the committed-text input method (IBus <-> clipboard) are written to the audit log with a timestamp.
// Repeated notices of the same method are not written again. The peer that counts inputs gets the current method via
// a copy it can read without taking a lock (textMethodNow)
func TestTextMethodAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: slog.New(slog.DiscardHandler), audit: al, textMethodLog: newTextMethodLog()}
	ss := newTestSession()
	s.cur = ss
	both := []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}
	for _, m := range []string{ipc.TextMethodIBus, ipc.TextMethodIBus, ipc.TextMethodClipboard, ipc.TextMethodIBus} {
		s.onHelperControl(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: m, Methods: both})
		if got, _ := s.textMethodNow.Load().(string); got != m {
			t.Fatalf("textMethodNow %q, want %q", got, m)
		}
	}
	al.Close()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r map[string]any
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatal(err)
		}
		if r["event"] != "text_method" || r["time"] == nil || r["session"] != audit.Ref(ss.sid) || r["conn"] != ss.conn {
			t.Fatalf("invalid line: %s", l)
		}
		got = append(got, r["previous"].(string)+"->"+r["method"].(string))
	}
	want := []string{"->ibus", "ibus->clipboard", "clipboard->ibus"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v want %v", got, want)
	}
}
