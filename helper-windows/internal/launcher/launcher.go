// Package launcher is the portable logic of the launcher service (cmd/y2-remote-launcher; docs/HELPER-WINDOWS.md
// sections 1 and 6, D6): which helpers should run for the console session, restarting them with a backoff, and the
// fixed command lines. The launcher has no channel to the gateway and reads no configuration from it.
package launcher

import (
	"log/slog"
	"strings"
	"sync"
	"time"
)

// NoSession is WTSGetActiveConsoleSessionId's value when no session is attached to the console.
const NoSession = 0xFFFFFFFF

// Roles of the helpers (the same names as the pipe roles).
const (
	RoleUser   = "user"
	RoleSecure = "secure"
)

// Want is the set of helpers that should run.
type Want struct {
	Session uint32
	User    bool // the user helper (only when someone is signed in to the console session)
	Secure  bool // the secure helper (whenever there is a console session: the sign-in screen is on Winlogon too)
}

// Desired decides the helpers for the console session.
func Desired(console uint32, userSignedIn bool) Want {
	if console == NoSession {
		return Want{Session: NoSession}
	}
	return Want{Session: console, User: userSignedIn, Secure: true}
}

// QuoteArg quotes one argument for CommandLineToArgvW and the Microsoft C runtime: no quotes when not needed,
// otherwise in double quotes with backslashes doubled before a quote and at the end.
func QuoteArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\v\"") {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\\':
			slashes++
		case '"':
			b.WriteString(strings.Repeat(`\`, slashes*2+1))
			b.WriteByte('"')
			slashes = 0
			continue
		default:
			b.WriteString(strings.Repeat(`\`, slashes))
			slashes = 0
		}
		if c != '\\' {
			b.WriteByte(c)
		}
	}
	b.WriteString(strings.Repeat(`\`, slashes*2))
	b.WriteByte('"')
	return b.String()
}

// CommandLine builds the fixed command line of a helper: the executable from the installation directory and its role.
func CommandLine(exe, role string) string {
	return QuoteArg(exe) + " -role " + QuoteArg(role)
}

// Backoff is the restart delay of one helper: 1 s after a crash, doubling up to 30 s while it keeps crashing, and back
// to 1 s once it has run for a minute (SR-06: a service-like restart after 1 s).
type Backoff struct {
	next    time.Duration
	started time.Time
}

const (
	backoffMin    = time.Second
	backoffMax    = 30 * time.Second
	backoffStable = time.Minute
)

// Started records a start.
func (b *Backoff) Started(now time.Time) { b.started = now }

// Exited returns the delay before the next start.
func (b *Backoff) Exited(now time.Time) time.Duration {
	if b.next == 0 || now.Sub(b.started) >= backoffStable {
		b.next = backoffMin
		return b.next
	}
	b.next = min(b.next*2, backoffMax)
	return b.next
}

// Proc is a started helper process.
type Proc interface {
	Done() <-chan struct{} // closed when the process has exited
	Kill()                 // terminate it (and its job)
}

// Spawner starts helpers (CreateProcessAsUser on Windows; a fake in tests).
type Spawner interface {
	Start(role string, session uint32) (Proc, error)
}

// Supervisor keeps the wanted helpers running.
type Supervisor struct {
	Spawner Spawner
	Log     *slog.Logger
	Now     func() time.Time
	Sleep   func(d time.Duration, stop <-chan struct{}) bool // waits d; false if stop was closed

	mu    sync.Mutex
	slots map[slotKey]*slot
	wg    sync.WaitGroup
}

type slotKey struct {
	role    string
	session uint32
}

type slot struct {
	stop chan struct{}
}

func (s *Supervisor) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Supervisor) sleep(d time.Duration, stop <-chan struct{}) bool {
	if s.Sleep != nil {
		return s.Sleep(d, stop)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-stop:
		return false
	}
}

// Reconcile starts the wanted helpers that are not running and stops the others.
func (s *Supervisor) Reconcile(w Want) {
	want := map[slotKey]bool{}
	if w.Session != NoSession {
		if w.User {
			want[slotKey{RoleUser, w.Session}] = true
		}
		if w.Secure {
			want[slotKey{RoleSecure, w.Session}] = true
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.slots == nil {
		s.slots = map[slotKey]*slot{}
	}
	for k, sl := range s.slots {
		if !want[k] {
			close(sl.stop)
			delete(s.slots, k)
			s.Log.Info("stopping helper", "role", k.role, "session", k.session)
		}
	}
	for k := range want {
		if _, ok := s.slots[k]; ok {
			continue
		}
		sl := &slot{stop: make(chan struct{})}
		s.slots[k] = sl
		s.wg.Add(1)
		go s.keep(k, sl)
	}
}

// Stop stops every helper and waits for them.
func (s *Supervisor) Stop() {
	s.Reconcile(Want{Session: NoSession})
	s.wg.Wait()
}

// keep runs one helper until its slot is stopped, restarting it with the backoff.
func (s *Supervisor) keep(k slotKey, sl *slot) {
	defer s.wg.Done()
	var b Backoff
	for {
		b.Started(s.now())
		p, err := s.Spawner.Start(k.role, k.session)
		if err != nil {
			s.Log.Warn("cannot start helper", "role", k.role, "session", k.session, "err", err)
		} else {
			s.Log.Info("helper started", "role", k.role, "session", k.session)
			select {
			case <-p.Done():
				s.Log.Warn("helper exited", "role", k.role, "session", k.session)
			case <-sl.stop:
				p.Kill()
				<-p.Done()
				return
			}
		}
		if !s.sleep(b.Exited(s.now()), sl.stop) {
			return
		}
	}
}
