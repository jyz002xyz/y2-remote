package ipc

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// setRetry shortens the reconnect waits for one test.
func setRetry(t *testing.T, min, dialMax, max, stable time.Duration) {
	t.Helper()
	old := [4]time.Duration{retryMin, retryDialMax, retryMax, stableAfter}
	retryMin, retryDialMax, retryMax, stableAfter = min, dialMax, max, stable
	t.Cleanup(func() { retryMin, retryDialMax, retryMax, stableAfter = old[0], old[1], old[2], old[3] })
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// acceptor accepts connections on path and passes each to handle; it counts the connections.
func acceptor(t *testing.T, path string, handle func(*proto.Conn, error)) *atomic.Int32 {
	t.Helper()
	l, err := proto.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var n atomic.Int32
	go func() {
		for {
			nc, err := proto.AcceptChecked(l)
			if err != nil {
				return
			}
			n.Add(1)
			go func() {
				if handle == nil { // close at once, before HELLO (like ssh to a guest without a helper)
					nc.Close()
					return
				}
				c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleHelper, Platform: proto.PlatformMock, Capabilities: []string{}}, 3*time.Second)
				if err != nil {
					nc.Close()
				}
				handle(c, err)
			}()
		}
	}()
	return &n
}

func runLogged(t *testing.T, path string, onStatus func(Status)) (*syncBuffer, func()) {
	t.Helper()
	buf := &syncBuffer{}
	l := NewLink(path, Handlers{OnStatus: onStatus}, slog.New(slog.NewTextHandler(buf, nil))) // Info and above
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	return buf, func() { cancel(); <-done }
}

// A peer that accepts and closes before HELLO: the waits double up to retryMax, and the failure is logged once
func TestRetryHandshakeFailuresBackOff(t *testing.T) {
	setRetry(t, 10*time.Millisecond, 20*time.Millisecond, 80*time.Millisecond, time.Second)
	path := filepath.Join(t.TempDir(), "helper.sock")
	n := acceptor(t, path, nil)
	logs, stop := runLogged(t, path, nil)
	time.Sleep(700 * time.Millisecond)
	stop()
	// waits 10, 20, 40, 80, 80, ... ms: about 10 attempts in 700 ms (without the back-off, about 70 at 10 ms)
	if got := n.Load(); got < 4 || got > 14 {
		t.Fatalf("%d attempts in 700 ms", got)
	}
	if c := strings.Count(logs.String(), "handshake with the helper failed"); c != 1 {
		t.Fatalf("logged %d times:\n%s", c, logs)
	}
}

// Connections that end soon after HELLO back off too; a connection that lasts stableAfter ends the run, which is
// logged once, and the next failure is logged again
func TestRetryShortConnectionsBackOffAndRecover(t *testing.T) {
	setRetry(t, 10*time.Millisecond, 20*time.Millisecond, 80*time.Millisecond, 150*time.Millisecond)
	path := filepath.Join(t.TempDir(), "helper.sock")
	var stable atomic.Bool
	n := acceptor(t, path, func(c *proto.Conn, err error) {
		if err != nil {
			return
		}
		if stable.Load() {
			time.Sleep(250 * time.Millisecond)
		}
		c.Close()
	})
	var connects atomic.Int32
	logs, stop := runLogged(t, path, func(s Status) {
		if s.Connected {
			connects.Add(1)
		}
	})
	defer stop()
	time.Sleep(500 * time.Millisecond)
	if got := n.Load(); got < 3 || got > 12 {
		t.Fatalf("%d short connections in 500 ms", got)
	}
	out := logs.String()
	if c := strings.Count(out, "ended soon after it was made"); c != 1 {
		t.Fatalf("short connection logged %d times:\n%s", c, out)
	}
	if c := strings.Count(out, "connected to the helper"); c != 1 {
		t.Fatalf("connection logged %d times at Info:\n%s", c, out)
	}
	stable.Store(true)
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logs.String(), "working again") {
		if time.Now().After(deadline) {
			t.Fatalf("no recovery logged:\n%s", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	stable.Store(false)
	deadline = time.Now().Add(3 * time.Second)
	for strings.Count(logs.String(), "ended soon after it was made") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the next run of failures was not logged:\n%s", logs)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A run of failures is logged again at its own level when the kind of failure changes (the helper's pipe was missing
// and is now there but refused), and repeats stay at Debug even when their error text differs
func TestRetryLogsChangedFailures(t *testing.T) {
	var buf bytes.Buffer
	l := &Link{log: slog.New(slog.NewTextHandler(&buf, nil))}
	var r retryState
	for _, f := range []struct{ msg, err string }{
		{"cannot connect", "not found"}, {"cannot connect", "not found again"},
		{"not the expected process", "owner"}, {"not the expected process", "owner"}, {"not the expected process", "session"},
		{"cannot connect", "not found"},
	} {
		l.failed(&r, time.Second, slog.LevelInfo, f.msg, "err", f.err)
	}
	out := buf.String()
	if c := strings.Count(out, "msg="); c != 3 {
		t.Fatalf("logged %d times at Info, want 3:\n%s", c, out)
	}
	if !strings.Contains(out, `msg="not the expected process" err=owner failures=3`) ||
		!strings.Contains(out, `msg="cannot connect" err="not found" failures=6`) {
		t.Fatalf("missing the changed failures:\n%s", out)
	}
}

// A helper that cannot be reached is retried at most every retryDialMax, logged once
func TestRetryDialFailures(t *testing.T) {
	setRetry(t, 10*time.Millisecond, 20*time.Millisecond, time.Second, time.Second)
	path := filepath.Join(t.TempDir(), "missing.sock")
	logs, stop := runLogged(t, path, nil)
	time.Sleep(300 * time.Millisecond)
	stop()
	if c := strings.Count(logs.String(), "cannot connect to the helper"); c != 1 {
		t.Fatalf("logged %d times:\n%s", c, logs)
	}
	// the helper appears: found within about retryDialMax
	_ = acceptor(t, path, func(c *proto.Conn, err error) {})
	var up atomic.Bool
	_, stop2 := runLogged(t, path, func(s Status) {
		if s.Connected {
			up.Store(true)
		}
	})
	defer stop2()
	deadline := time.Now().Add(time.Second)
	for !up.Load() {
		if time.Now().After(deadline) {
			t.Fatal("not connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
