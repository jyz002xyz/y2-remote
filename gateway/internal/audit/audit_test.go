package audit

import (
	"bufio"
	"encoding/json"
	"fmt"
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

// The file does not grow without a limit, and the one before is kept
func TestAuditSizeLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.maxSize = 1000
	for i := range 100 {
		l.Write("x", map[string]any{"n": i})
	}
	last := func(p string) (n float64) {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) == 0 || len(b) > 1000 {
			t.Fatalf("%s: %d bytes", p, len(b))
		}
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		var m map[string]any
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &m); err != nil {
			t.Fatal(err)
		}
		return m["n"].(float64)
	}
	if n := last(path); n != 99 {
		t.Fatalf("the last event in the file is %v", n)
	}
	if n := last(path + OldSuffix); n >= 99 || n < 50 {
		t.Fatalf("the last event in the file before is %v", n)
	}
}

// Two gateways may write to the same file: when one replaces it, no event of the other one is lost
func TestAuditSharedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	open := func() *Log {
		l, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		l.maxSize = 2000
		return l
	}
	busy, quiet := open(), open()
	for i := range 100 {
		busy.Write("busy", map[string]any{"n": i})
		if i%20 == 19 {
			quiet.Write("quiet", map[string]any{"n": i})
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), `"quiet"`) {
				t.Fatalf("event %d of the quiet gateway is not in the file", i)
			}
			if !strings.Contains(string(b), fmt.Sprintf(`"n":%d`, i)) || len(b) > 2000 {
				t.Fatalf("%d bytes", len(b))
			}
		}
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
