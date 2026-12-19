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

// 確定文字列の入れ方の切り替え（IBus ⇄ クリップボード）は、時刻つきで監査ログに残す。同じ方法の通知はくり返し書かない。
// 入力の件数を数えるピアには、ロックを取らずに読める写し（textMethodNow）で今の方法を渡す
func TestTextMethodAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	al, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{log: slog.New(slog.DiscardHandler), audit: al}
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
			t.Fatalf("行が不正: %s", l)
		}
		got = append(got, r["previous"].(string)+"→"+r["method"].(string))
	}
	want := []string{"→ibus", "ibus→clipboard", "clipboard→ibus"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("got %v want %v", got, want)
	}
}
