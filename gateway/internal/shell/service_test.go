//go:build linux

package shell_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/grants"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell/shelltest"
	"github.com/jyz002xyz/y2-remote/ipc"
)

const (
	rpID   = "rd.example.net"
	origin = "https://host1.rd.example.net:8443"
)

type bench struct {
	t     *testing.T
	svc   *shell.Service
	sock  string
	creds string
	store *auth.Store
	echo  *shelltest.Echo
	lock  atomic.Int32 // shell.LockState
	shown chan int     // what was shown on the desktop
	mine  *shelltest.Passkey
	stop  func()
}

func newBench(t *testing.T, whenLocked bool) *bench {
	t.Helper()
	dir, err := os.MkdirTemp("", "y2") // a short path, for the socket
	if err != nil {
		t.Fatal(err)
	}
	b := &bench{t: t, sock: filepath.Join(dir, "r", "s.sock"), creds: filepath.Join(dir, "cred"), echo: &shelltest.Echo{}, shown: make(chan int, 100)}
	b.lock.Store(int32(shell.LockOff))
	if b.store, err = auth.OpenStore(b.creds, rpID); err != nil {
		t.Fatal(err)
	}
	b.mine = shelltest.NewPasskey(t, b.store, rpID, origin, "phone")
	b.allow(b.mine, true)
	b.svc, err = shell.NewService(shell.Config{RPID: rpID, Origins: []string{origin}, CredDir: b.creds, WhenLocked: whenLocked,
		Lock: func(context.Context) shell.LockState { return shell.LockState(b.lock.Load()) }, Starter: b.echo,
		Notify: func(n int) { b.shown <- n }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	l, err := ipc.ListenSameUser(b.sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- b.svc.Serve(ctx, l) }()
	b.stop = sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("the service does not stop")
		}
		_ = os.RemoveAll(dir)
	})
	t.Cleanup(b.stop)
	return b
}

func (b *bench) allow(p *shelltest.Passkey, on bool) {
	b.t.Helper()
	f, err := grants.Load(b.creds, rpID)
	if err == nil {
		err = f.Set(b.creds, p.EncodedID(), p.Public, grants.Shell, on)
	}
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *bench) dial() *shell.Conn {
	b.t.Helper()
	c, err := shell.Dial(b.sock)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(c.Close)
	return c
}

func (b *bench) ask(c *shell.Conn, q shell.Request) shell.Reply {
	b.t.Helper()
	r, err := c.Ask(q)
	if err != nil {
		b.t.Fatal(err)
	}
	return r
}

func (b *bench) begin(c *shell.Conn, p *shelltest.Passkey) json.RawMessage {
	b.t.Helper()
	r := b.ask(c, shell.Request{Cmd: "begin", Passkey: p.EncodedID()})
	if r.Error != "" {
		b.t.Fatalf("begin: %s", r.Error)
	}
	return r.Options
}

var size = shell.Size{Cols: 80, Rows: 24}

func open(a json.RawMessage) shell.Request {
	return shell.Request{Cmd: "open", Assertion: a, Size: size}
}

func (b *bench) opened() *shell.Conn {
	b.t.Helper()
	c := b.dial()
	if r := b.ask(c, open(b.mine.Answer(b.t, b.begin(c, b.mine)))); r.Error != "" || !r.Keeps {
		b.t.Fatalf("%+v", r)
	}
	return c
}

// end reads until the terminal ends and returns the reason.
func (b *bench) end(c *shell.Conn) string {
	b.t.Helper()
	got := make(chan string, 1)
	go func() {
		for {
			_, end, err := c.Read()
			if end != nil {
				got <- end.Reason
				return
			}
			if err != nil {
				got <- "error: " + err.Error()
				return
			}
		}
	}()
	select {
	case s := <-got:
		return s
	case <-time.After(10 * time.Second):
		b.t.Fatal("the terminal does not end")
		return ""
	}
}

func TestOpen(t *testing.T) {
	b := newBench(t, false)
	c := b.opened()
	if n := <-b.shown; n != 1 {
		t.Fatalf("shown on the desktop: %d", n)
	}
	if err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if got, end, err := c.Read(); string(got) != "hello" || end != nil || err != nil {
		t.Fatalf("%q %v %v", got, end, err)
	}
	if err := c.Resize(shell.Size{Cols: 40, Rows: 50}); err != nil {
		t.Fatal(err)
	}
	if err := c.Write([]byte("exit")); err != nil {
		t.Fatal(err)
	}
	if r := b.end(c); r != shell.EndExited {
		t.Fatalf("reason %q", r)
	}
	if n := <-b.shown; n != 0 {
		t.Fatalf("shown on the desktop: %d", n)
	}
	if n, z := b.echo.Seen(); n != 1 || !slices.Equal(z, []shell.Size{size, {Cols: 40, Rows: 50}}) {
		t.Fatalf("%d terminals, sizes %v", n, z)
	}
}

// Without the grant, for a passkey that is not there, or with a file that cannot be read, there is not even a challenge
func TestNotAllowed(t *testing.T) {
	b := newBench(t, false)
	other := shelltest.NewPasskey(t, b.store, rpID, origin, "tablet")
	c := b.dial()
	for name, id := range map[string]string{"not granted": other.EncodedID(), "unknown": "AAAA", "none": ""} {
		if r := b.ask(c, shell.Request{Cmd: "begin", Passkey: id}); r.Error != shell.ErrNotAllowed || r.Options != nil {
			t.Errorf("%s: %+v", name, r)
		}
	}
	if err := os.WriteFile(grants.Path(b.creds, rpID), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := b.ask(c, shell.Request{Cmd: "begin", Passkey: b.mine.EncodedID()}); r.Error != shell.ErrInternal {
		t.Errorf("unreadable grants: %+v", r)
	}
	if n, _ := b.echo.Seen(); n != 0 {
		t.Fatalf("%d terminals were started", n)
	}
}

// A grant whose passkey was deleted allows nothing
func TestGrantOfDeletedPasskey(t *testing.T) {
	b := newBench(t, false)
	shelltest.NewPasskey(t, b.store, rpID, origin, "tablet")
	c := b.dial()
	opts := b.begin(c, b.mine)
	if _, err := b.store.Delete(b.mine.ID); err != nil {
		t.Fatal(err)
	}
	if r := b.ask(c, open(b.mine.Answer(t, opts))); r.Error != shell.ErrNotAllowed {
		t.Errorf("deleted after the challenge: %+v", r)
	}
	if r := b.ask(c, shell.Request{Cmd: "begin", Passkey: b.mine.EncodedID()}); r.Error != shell.ErrNotAllowed {
		t.Errorf("deleted: %+v", r)
	}

	// Another passkey that comes with the ID of the deleted one does not get its grant
	rec, _ := b.store.Get(shelltest.NewPasskey(t, b.store, rpID, origin, "other").ID)
	rec.Credential.ID = b.mine.ID
	if err := b.store.Add(rec); err != nil {
		t.Fatal(err)
	}
	if r := b.ask(c, shell.Request{Cmd: "begin", Passkey: b.mine.EncodedID()}); r.Error != shell.ErrNotAllowed {
		t.Errorf("another passkey with the same ID: %+v", r)
	}
}

// A passkey that is waited for does not hold up the end of the service
func TestStopsWhileAsking(t *testing.T) {
	b := newBench(t, false)
	c := b.dial()
	b.begin(c, b.mine)
	start := time.Now()
	b.stop()
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("it took %v", d)
	}
}

// More connections than the service takes are closed at once
func TestTooManyConnections(t *testing.T) {
	b := newBench(t, false)
	for range 16 {
		b.ask(b.dial(), shell.Request{Cmd: "status"})
	}
	if r, err := b.dial().Ask(shell.Request{Cmd: "status"}); err == nil {
		t.Errorf("answered: %+v", r)
	}
}

// Only the right answer to this challenge, given once, opens a terminal
func TestAnswers(t *testing.T) {
	b := newBench(t, false)
	other := shelltest.NewPasskey(t, b.store, rpID, origin, "tablet")
	b.allow(other, true)
	for name, change := range map[string]func(p *shelltest.Passkey){
		"no user verification": func(p *shelltest.Passkey) { p.Flags = 0x01 },
		"no user presence":     func(p *shelltest.Passkey) { p.Flags = 0x04 },
		"other Origin":         func(p *shelltest.Passkey) { p.Origin = "https://host2.rd.example.net:8443" },
		"other RP ID":          func(p *shelltest.Passkey) { p.RPID = "example.net" },
		"other key":            func(p *shelltest.Passkey) { p.Key = other.Key },
		"other passkey":        func(p *shelltest.Passkey) { *p = *other },
		"other user":           func(p *shelltest.Passkey) { p.UserHandle = []byte("somebody") },
	} {
		p := *b.mine
		change(&p)
		c := b.dial()
		if r := b.ask(c, open(p.Answer(t, b.begin(c, b.mine)))); r.Error != shell.ErrVerify {
			t.Errorf("%s: %+v", name, r)
		}
	}
	c, d := b.dial(), b.dial()
	good := b.mine.Answer(t, b.begin(c, b.mine))
	b.begin(d, b.mine)
	for name, r := range map[string]shell.Reply{
		"answer to the challenge of another connection": b.ask(d, open(good)),
		"no challenge":      b.ask(b.dial(), open(good)),
		"nonsense":          b.ask(c, open(json.RawMessage(`{"id":1}`))),
		"after a wrong try": b.ask(c, open(good)),
	} {
		if r.Error == "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	old := b.mine.Answer(t, b.begin(c, b.mine))
	b.begin(c, b.mine)
	if r := b.ask(c, open(old)); r.Error != shell.ErrVerify {
		t.Errorf("answer to an earlier challenge: %+v", r)
	}
	a := b.mine.Answer(t, b.begin(c, b.mine))
	if r := b.ask(c, shell.Request{Cmd: "open", Assertion: a}); r.Error != shell.ErrBadRequest {
		t.Errorf("no size: %+v", r)
	}
	b.svc.SetAnswerTime(time.Millisecond)
	a = b.mine.Answer(t, b.begin(c, b.mine))
	time.Sleep(20 * time.Millisecond)
	if r := b.ask(c, open(a)); r.Error != shell.ErrVerify {
		t.Errorf("too late: %+v", r)
	}
	if n, _ := b.echo.Seen(); n != 0 {
		t.Fatalf("%d terminals were started", n)
	}
}

func TestLock(t *testing.T) {
	b := newBench(t, false)
	for _, l := range []shell.LockState{shell.LockOn, shell.LockUnknown} {
		b.lock.Store(int32(l))
		c := b.dial()
		if r := b.ask(c, shell.Request{Cmd: "begin", Passkey: b.mine.EncodedID()}); r.Error != shell.ErrLocked {
			t.Errorf("%v: %+v", l, r)
		}
		b.lock.Store(int32(shell.LockOff))
		a := b.mine.Answer(t, b.begin(c, b.mine))
		b.lock.Store(int32(l))
		if r := b.ask(c, open(a)); r.Error != shell.ErrLocked {
			t.Errorf("%v after the challenge: %+v", l, r)
		}
		b.lock.Store(int32(shell.LockOff))
		c = b.opened()
		b.lock.Store(int32(l))
		if r := b.end(c); r != shell.EndLocked {
			t.Errorf("%v while open: %q", l, r)
		}
	}
	b.lock.Store(int32(shell.LockNoDesktop))
	b.opened()

	b = newBench(t, true)
	b.lock.Store(int32(shell.LockOn))
	c := b.opened()
	time.Sleep(1500 * time.Millisecond) // longer than it takes to notice
	if err := c.Write([]byte("still here")); err != nil {
		t.Fatal(err)
	}
	if got, _, err := c.Read(); string(got) != "still here" {
		t.Errorf("shell-when-locked: %q %v", got, err)
	}
}

// Taking the grant away, deleting the passkey, and the owner's command each end an open terminal
func TestEndsOpenTerminal(t *testing.T) {
	b := newBench(t, false)
	shelltest.NewPasskey(t, b.store, rpID, origin, "tablet")
	c := b.opened()
	b.allow(b.mine, false)
	if r := b.end(c); r != shell.EndRevoked {
		t.Errorf("grant taken away: %q", r)
	}
	b.allow(b.mine, true)
	c = b.opened()
	if r, err := shell.Call(b.sock, shell.Request{Cmd: "status"}); err != nil || r.Open != 1 || r.RPID != rpID || r.CredDir != b.creds {
		t.Errorf("status %+v %v", r, err)
	}
	if _, err := shell.Call(b.sock, shell.Request{Cmd: "close"}); err != nil {
		t.Error(err)
	}
	if r := b.end(c); r != shell.EndHost {
		t.Errorf("closed on the host: %q", r)
	}
	c = b.opened()
	if _, err := b.store.Delete(b.mine.ID); err != nil {
		t.Fatal(err)
	}
	if r := b.end(c); r != shell.EndRevoked {
		t.Errorf("passkey deleted: %q", r)
	}
}

func TestTooMany(t *testing.T) {
	b := newBench(t, false)
	var all []*shell.Conn
	for range 4 {
		all = append(all, b.opened())
	}
	c := b.dial()
	if r := b.ask(c, open(b.mine.Answer(t, b.begin(c, b.mine)))); r.Error != shell.ErrTooMany {
		t.Fatalf("%+v", r)
	}
	all[0].Close()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if r, err := shell.Call(b.sock, shell.Request{Cmd: "status"}); err == nil && r.Open == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a terminal whose gateway went away is still counted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.opened()
}
