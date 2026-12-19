package launcher

import (
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

func TestDesired(t *testing.T) {
	if w := Desired(NoSession, true); w.User || w.Secure {
		t.Fatalf("no console session: %+v", w)
	}
	if w := Desired(1, false); w.User || !w.Secure || w.Session != 1 {
		t.Fatalf("sign-in screen: %+v", w)
	}
	if w := Desired(2, true); !w.User || !w.Secure {
		t.Fatalf("signed in: %+v", w)
	}
}

func TestQuoteArg(t *testing.T) {
	for in, want := range map[string]string{
		"user":                                  "user",
		"":                                      `""`,
		`C:\Program Files\y2-remote\helper.exe`: `"C:\Program Files\y2-remote\helper.exe"`,
		`C:\dir with space\`:                    `"C:\dir with space\\"`,
		`a"b`:                                   `"a\"b"`,
		`a\"b`:                                  `"a\\\"b"`,
		`C:\no\space\x.exe`:                     `C:\no\space\x.exe`,
	} {
		if got := QuoteArg(in); got != want {
			t.Errorf("QuoteArg(%q) = %s, want %s", in, got, want)
		}
	}
	if got := CommandLine(`C:\Program Files\y2-remote\helper-windows.exe`, RoleSecure); got != `"C:\Program Files\y2-remote\helper-windows.exe" -role secure` {
		t.Fatalf("CommandLine = %s", got)
	}
}

func TestBackoff(t *testing.T) {
	var b Backoff
	t0 := time.Unix(0, 0)
	b.Started(t0)
	var got []time.Duration
	for i := 0; i < 7; i++ {
		got = append(got, b.Exited(t0.Add(time.Second)))
	}
	want := []time.Duration{1, 2, 4, 8, 16, 30, 30}
	for i := range want {
		if got[i] != want[i]*time.Second {
			t.Fatalf("delays %v", got)
		}
	}
	b.Started(t0)
	if d := b.Exited(t0.Add(2 * time.Minute)); d != time.Second {
		t.Fatalf("after a long run: %v", d)
	}
}

type fakeProc struct {
	done chan struct{}
	once sync.Once
}

func (p *fakeProc) Done() <-chan struct{} { return p.done }
func (p *fakeProc) Kill()                 { p.once.Do(func() { close(p.done) }) }

type fakeSpawner struct {
	mu      sync.Mutex
	started map[string]int
	procs   map[string]*fakeProc
	fail    bool
}

func (f *fakeSpawner) Start(role string, session uint32) (Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.started[role]++
	if f.fail {
		return nil, errors.New("no user token")
	}
	p := &fakeProc{done: make(chan struct{})}
	f.procs[role] = p
	return p, nil
}

func (f *fakeSpawner) count(role string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started[role]
}

func (f *fakeSpawner) proc(role string) *fakeProc {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.procs[role]
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestSupervisor(t *testing.T) {
	sp := &fakeSpawner{started: map[string]int{}, procs: map[string]*fakeProc{}}
	s := &Supervisor{Spawner: sp, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sleep: func(d time.Duration, stop <-chan struct{}) bool {
			select {
			case <-stop:
				return false
			default:
				return true
			}
		}}
	s.Reconcile(Desired(1, false))
	waitFor(t, func() bool { return sp.count(RoleSecure) == 1 })
	if sp.count(RoleUser) != 0 {
		t.Fatal("user helper started without a signed-in user")
	}
	s.Reconcile(Desired(1, true))
	waitFor(t, func() bool { return sp.count(RoleUser) == 1 })
	// a crash is restarted
	sp.proc(RoleUser).Kill()
	waitFor(t, func() bool { return sp.count(RoleUser) == 2 })
	// sign-out stops the user helper only
	u := sp.proc(RoleUser)
	s.Reconcile(Desired(1, false))
	waitFor(t, func() bool {
		select {
		case <-u.Done():
			return true
		default:
			return false
		}
	})
	if sp.count(RoleSecure) != 1 {
		t.Fatal("secure helper restarted without reason")
	}
	sec := sp.proc(RoleSecure)
	s.Stop()
	select {
	case <-sec.Done():
	default:
		t.Fatal("secure helper not stopped")
	}
}
