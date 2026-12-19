package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAuditAppendsJSONLinesWithPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "y2-remote", "audit.log")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	l.Write("login_success", map[string]any{"session": Ref("secret-session-id"), "event": "overwritten"})
	l.Write("release_all", map[string]any{"reason": "peer disconnected"})
	l.Close()

	// Reopening appends
	l, _ = Open(path)
	l.Write("logout", nil)
	l.Close()

	if runtime.GOOS != "windows" { // Windows: private DACLs, tested in ipc/safefile
		fi, _ := os.Stat(path)
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("file %v", fi.Mode())
		}
		if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
			t.Fatalf("directory %v", di.Mode())
		}
	}
	f, _ := os.Open(path)
	defer f.Close()
	var events []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("not JSON Lines: %q", sc.Text())
		}
		if m["time"] == nil {
			t.Fatal("time is missing")
		}
		events = append(events, m["event"].(string))
		if strings.Contains(sc.Text(), "secret-session-id") {
			t.Fatal("the session ID is written in plain text")
		}
	}
	if strings.Join(events, ",") != "login_success,release_all,logout" {
		t.Fatalf("events: %v", events)
	}
}

func TestRef(t *testing.T) {
	if Ref("") != "" || len(Ref("x")) != 16 || Ref("a") == Ref("b") {
		t.Fatal("unexpected Ref format")
	}
}

func TestNilLogIsNoop(t *testing.T) {
	var l *Log
	l.Write("x", nil)
	_ = l.Close()
}
