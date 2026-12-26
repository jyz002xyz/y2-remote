package server

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gwipc "github.com/jyz002xyz/y2-remote/gateway/internal/ipc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestCheckHelperTrust(t *testing.T) {
	for _, c := range []struct {
		trust  string
		layout bool
		ok     bool
	}{
		{"", false, true}, {"normal", false, true}, {"normal", true, true},
		{"low", true, true}, {"low", false, false}, {"Low", true, false}, {"none", true, false},
	} {
		if err := CheckHelperTrust(c.trust, c.layout); (err == nil) != c.ok {
			t.Errorf("%q, layout set %v: %v", c.trust, c.layout, err)
		}
	}
}

func TestLowTrustTellsClient(t *testing.T) {
	for trust, want := range map[string]bool{"": false, HelperTrustNormal: false, HelperTrustLow: true} {
		s := &Server{cfg: Config{HelperTrust: trust}, link: gwipc.NewLink("unused", gwipc.Handlers{}, slog.New(slog.DiscardHandler))}
		if got := s.helperStatusMsg()["copy_by_tap"]; got != want {
			t.Errorf("%q: copy_by_tap %v", trust, got)
		}
	}
}

// A helper that keeps reporting changes does not fill the log, and the log says how much is missing
func TestHelperLogLimited(t *testing.T) {
	var out bytes.Buffer
	now := time.Now()
	s := &Server{log: slog.New(slog.NewTextHandler(&out, nil)),
		helperLog: ratelimit.New(helperLogRate, helperLogBurst).WithClock(func() time.Time { return now })}
	for range 1000 {
		s.logHelper(slog.LevelInfo, "report")
	}
	if n := strings.Count(out.String(), "\n"); n != helperLogBurst {
		t.Errorf("%d lines", n)
	}
	out.Reset()
	now = now.Add(2 * time.Second)
	s.logHelper(slog.LevelInfo, "report")
	s.logHelper(slog.LevelInfo, "report")
	if got := out.String(); strings.Count(got, "records_left_out_before=940") != 1 || strings.Count(got, "\n") != 2 {
		t.Errorf("got %s", got)
	}
}

// Many copies on the host in a short time: the client hears of the first at once and of the last a little later
func TestClipAnnouncer(t *testing.T) {
	var a clipAnnouncer
	var mu sync.Mutex
	var got []ipc.Message
	send := func(m ipc.Message) { mu.Lock(); got = append(got, m); mu.Unlock() }
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(got) }
	msgs := make([]ipc.Message, 100)
	for i := range msgs {
		msgs[i] = &ipc.ClipControl{Kind: ipc.ClipAvailable, ClipKind: ipc.ClipText, Items: []ipc.ClipItem{{Size: int64(i + 1)}}}
		a.pass(msgs[i], send)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d at once", n)
	}
	for deadline := time.Now().Add(5 * time.Second); count() < 2 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2 * clipAnnounceEvery)
	mu.Lock()
	if len(got) != 2 || got[0] != msgs[0] || got[1] != msgs[99] {
		t.Errorf("got %d messages", len(got))
	}
	mu.Unlock()

	// what waits is forgotten when the helper goes away
	a.pass(msgs[1], send)
	a.pass(msgs[2], send)
	a.drop()
	time.Sleep(2 * clipAnnounceEvery)
	if n := count(); n != 3 {
		t.Errorf("%d messages after drop, want 3", n)
	}
}

// What the helper says about the keyboard layout counts only with normal trust
func TestLowTrustHostLayout(t *testing.T) {
	for trust, want := range map[string]string{HelperTrustNormal: "jp", HelperTrustLow: ""} {
		s := newTestServer(t, base())
		s.cfg.HelperTrust = trust
		path := filepath.Join(t.TempDir(), "run", "helper.sock")
		startTestHelperLayout(t, path, nil, "jp")
		s.link = gwipc.NewLink(path, gwipc.Handlers{}, slog.New(slog.DiscardHandler))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.link.Run(ctx); close(done) }()
		for deadline := time.Now().Add(3 * time.Second); !s.link.Status().Connected && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		if got := s.link.Status().Hello.HostLayout; got != "jp" {
			t.Errorf("%s: the helper reported %q", trust, got)
		}
		if got := s.hostLayout(); got.Detected != want {
			t.Errorf("%s: %+v", trust, got)
		}
		cancel()
		<-done
	}
}
