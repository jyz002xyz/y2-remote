package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditAppendsJSONLinesWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "y2-remote", "audit.log")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.Write("login_success", map[string]any{"session": Ref("secret-session-id"), "event": "上書きされる"})
	l.Write("release_all", map[string]any{"reason": "ピア切断"})
	l.Close()

	// 開き直して追記される
	l, _ = Open(path)
	l.Write("logout", nil)
	l.Close()

	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("ファイル %v", fi.Mode())
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Fatalf("ディレクトリ %v", di.Mode())
	}
	f, _ := os.Open(path)
	defer f.Close()
	var events []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("JSON Lines ではありません: %q", sc.Text())
		}
		if m["time"] == nil {
			t.Fatal("time がありません")
		}
		events = append(events, m["event"].(string))
		if strings.Contains(sc.Text(), "secret-session-id") {
			t.Fatal("セッション ID を平文で書いています")
		}
	}
	if strings.Join(events, ",") != "login_success,release_all,logout" {
		t.Fatalf("events: %v", events)
	}
}

func TestRef(t *testing.T) {
	if Ref("") != "" || len(Ref("x")) != 16 || Ref("a") == Ref("b") {
		t.Fatal("Ref の書式")
	}
}

func TestNilLogIsNoop(t *testing.T) {
	var l *Log
	l.Write("x", nil)
	_ = l.Close()
}
