package crashloop

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestMain(m *testing.M) {
	done := ipc.TestSandbox()
	code := m.Run()
	done()
	os.Exit(code)
}

func TestBegin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "y2-remote", "gateway.starts")
	now := time.Unix(1_800_000_000, 0)
	start := func(want bool) func() {
		t.Helper()
		end, err := begin(path, now)
		if (err == nil) != want {
			t.Fatalf("started: %v, want %v (%v)", err == nil, want, err)
		}
		return end
	}
	for range 3 * Limit { // waits for Tailscale, or gets new settings: an orderly end each time
		start(true)()
		now = now.Add(time.Second)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("an orderly end left its note: %v", err)
	}
	for range Limit { // crashes, with an orderly end in between, which does not make up for them
		start(true)
		now = now.Add(5 * time.Second)
	}
	start(false)
	start(true) // by hand: as many tries again
	for range Limit - 1 {
		start(true)
	}
	start(false)

	for range 3 * Limit { // now and then only
		start(true)
		now = now.Add(Window / (Limit - 1))
	}
	now = now.Add(-24 * time.Hour) // the clock was wrong: what is in the future is not counted for ever
	for range Limit {
		start(true)
	}
	start(false)
	if err := os.WriteFile(path, []byte("x\n\x00\n99999999999999999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	start(true)()
}

// Outside a service nothing is noted
func TestBeginNoService(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("SYSTEMD_EXEC_PID", "1") // of the terminal it runs in, for example
	for range Limit + 1 {
		if _, err := Begin("gateway"); err != nil {
			t.Fatal(err)
		}
	}
	if f, _ := os.ReadDir(dir); len(f) != 0 {
		t.Errorf("%v", f)
	}
}
