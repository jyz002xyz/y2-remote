package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/grants"
	"github.com/jyz002xyz/y2-remote/ipc"
)

const (
	// answerTime is how long the passkey has to answer.
	answerTime = 60 * time.Second
	// maxOpen is how many terminals can be open at once, maxConns how many connections (with those that only ask).
	maxOpen  = 4
	maxConns = 16
	// watchInterval is how often it is checked whether an open terminal may stay open.
	watchInterval = time.Second
	// ioTime limits the time that a connection without a terminal stays open without a request.
	ioTime = answerTime + 10*time.Second
)

// LockState is whether the desktop of the owner is locked.
type LockState int

// Lock states
const (
	LockUnknown LockState = iota // treated as locked
	LockOff
	LockOn
	LockNoDesktop // the owner has no desktop on this machine, so there is nothing to lock
)

// Terminal is a running terminal.
type Terminal interface {
	io.ReadWriteCloser // Close disconnects; a terminal that Keeps goes on
	Resize(Size) error
}

// Starter opens the terminal, or connects to the one that is there already.
type Starter interface {
	Start(Size) (t Terminal, resumed bool, err error)
	Keeps() bool
}

// Config is what the service needs. Everything that decides about access is read by the service itself.
type Config struct {
	RPID    string
	Origins []string
	CredDir string
	// WhenLocked allows terminals while the desktop is locked (shell-when-locked).
	WhenLocked bool
	Lock       func(context.Context) LockState
	Starter    Starter
	// Notify shows on the desktop how many terminals are open (nil: not at all).
	Notify func(open int)
	Log    *slog.Logger
}

// Service opens terminals for the gateway.
type Service struct {
	cfg Config
	wa  *webauthn.WebAuthn

	answerTime time.Duration // answerTime (tests shorten it)

	mu    sync.Mutex
	conns int
	open  map[*session]struct{}
}

type session struct {
	passkey string
	end     func(reason string)
}

// NewService checks the configuration.
func NewService(cfg Config) (*Service, error) {
	wa, err := webauthn.New(&webauthn.Config{RPID: cfg.RPID, RPDisplayName: "y2-remote", RPOrigins: cfg.Origins})
	if err != nil {
		return nil, err
	}
	return &Service{cfg: cfg, wa: wa, answerTime: answerTime, open: map[*session]struct{}{}}, nil
}

// Serve answers connections on l (ipc.ListenSameUser) until ctx is done.
func (s *Service) Serve(ctx context.Context, l net.Listener) error {
	defer context.AfterFunc(ctx, func() { _ = l.Close() })()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer s.CloseAll(EndStopped)
	for {
		c, err := ipc.AcceptSameUser(l)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if ipc.IsPeerRejected(err) {
				s.cfg.Log.Warn("rejected a connection", "err", err)
				continue
			}
			return err
		}
		s.mu.Lock()
		full := s.conns >= maxConns
		if !full {
			s.conns++
		}
		s.mu.Unlock()
		if full {
			_ = c.Close()
			continue
		}
		wg.Go(func() {
			defer c.Close()
			s.handle(ctx, c)
			s.mu.Lock()
			s.conns--
			s.mu.Unlock()
		})
	}
}

// CloseAll disconnects all terminals.
func (s *Service) CloseAll(reason string) {
	s.mu.Lock()
	var all []*session
	for ss := range s.open {
		all = append(all, ss)
	}
	s.mu.Unlock()
	for _, ss := range all {
		ss.end(reason)
	}
}

// owner is the WebAuthn user with only the passkey in question.
type owner struct {
	id   []byte
	cred webauthn.Credential
}

func (o owner) WebAuthnID() []byte                         { return o.id }
func (o owner) WebAuthnName() string                       { return "owner" }
func (o owner) WebAuthnDisplayName() string                { return "y2-remote owner" }
func (o owner) WebAuthnCredentials() []webauthn.Credential { return []webauthn.Credential{o.cred} }

// allowed looks up the passkey and whether it may open terminals, reading both files anew.
func (s *Service) allowed(passkey string) (owner, bool, error) {
	f, err := auth.ReadStore(s.cfg.CredDir, s.cfg.RPID)
	if err != nil {
		return owner{}, false, err
	}
	g, err := grants.Load(s.cfg.CredDir, s.cfg.RPID)
	if err != nil {
		return owner{}, false, err
	}
	for _, r := range f.Records {
		if r.ID() == passkey && g.Has(passkey, r.Credential.PublicKey, grants.Shell) {
			return owner{f.UserID, r.Credential}, true, nil
		}
	}
	return owner{}, false, nil
}

// locked reports whether the lock forbids a terminal.
func (s *Service) locked(ctx context.Context) bool {
	if s.cfg.WhenLocked {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	switch s.cfg.Lock(ctx) {
	case LockOff, LockNoDesktop:
		return false
	case LockUnknown:
		s.cfg.Log.Warn("cannot tell whether the desktop is locked; treating it as locked", "setting", "shell-when-locked")
	}
	return true
}

// handle answers the requests of one connection. A challenge belongs to the connection it was made on, is good for one
// try, and is gone with the connection.
func (s *Service) handle(ctx context.Context, c net.Conn) {
	stopping := context.AfterFunc(ctx, func() { _ = c.Close() }) // run closes it by itself, after saying why
	defer stopping()
	var pending *webauthn.SessionData
	var passkey string
	for {
		_ = c.SetDeadline(time.Now().Add(ioTime))
		typ, p, err := readFrame(c)
		if err != nil || typ != frameRequest {
			return
		}
		var q Request
		if err := json.Unmarshal(p, &q); err != nil {
			_ = writeJSON(c, frameReply, Reply{Error: ErrBadRequest})
			return
		}
		switch q.Cmd {
		case "status":
			s.mu.Lock()
			n := len(s.open)
			s.mu.Unlock()
			err = writeJSON(c, frameReply, Reply{Open: n, RPID: s.cfg.RPID, CredDir: s.cfg.CredDir, WhenLocked: s.cfg.WhenLocked,
				Keeps: s.cfg.Starter.Keeps()})
		case "close":
			s.CloseAll(EndHost)
			err = writeJSON(c, frameReply, Reply{})
		case "begin":
			var r Reply
			r, pending = s.begin(ctx, q.Passkey)
			passkey = q.Passkey
			err = writeJSON(c, frameReply, r)
		case "open":
			data := pending
			pending = nil
			if code := s.check(ctx, passkey, data, q); code != "" {
				err = writeJSON(c, frameReply, Reply{Error: code})
				break
			}
			if !stopping() {
				return // the service is stopping
			}
			_ = c.SetDeadline(time.Time{})
			s.run(ctx, c, passkey, q.Size)
			return
		default:
			err = writeJSON(c, frameReply, Reply{Error: ErrBadRequest})
		}
		if err != nil {
			return
		}
	}
}

func (s *Service) begin(ctx context.Context, passkey string) (Reply, *webauthn.SessionData) {
	o, ok, err := s.allowed(passkey)
	switch {
	case err != nil:
		s.cfg.Log.Error("cannot read the passkeys or their grants", "err", err)
		return Reply{Error: ErrInternal}, nil
	case !ok:
		return Reply{Error: ErrNotAllowed}, nil
	case s.locked(ctx): // checked again when opening; here it saves the owner the trouble
		return Reply{Error: ErrLocked}, nil
	}
	opts, data, err := s.wa.BeginLogin(o, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		s.cfg.Log.Error("cannot make a challenge", "err", err)
		return Reply{Error: ErrInternal}, nil
	}
	data.Expires = time.Now().Add(s.answerTime)
	b, err := json.Marshal(opts)
	if err != nil {
		return Reply{Error: ErrInternal}, nil
	}
	return Reply{Options: b}, data
}

// check decides about opening a terminal ("" means yes).
func (s *Service) check(ctx context.Context, passkey string, data *webauthn.SessionData, q Request) string {
	if data == nil {
		return ErrVerify
	}
	if !q.Size.Valid() {
		return ErrBadRequest
	}
	o, ok, err := s.allowed(passkey)
	if err != nil {
		s.cfg.Log.Error("cannot read the passkeys or their grants", "err", err)
		return ErrInternal
	}
	if !ok {
		return ErrNotAllowed
	}
	a, err := protocol.ParseCredentialRequestResponseBytes(q.Assertion)
	if err != nil {
		s.cfg.Log.Warn("refused to open a terminal", "reason", "parse")
		return ErrVerify
	}
	// This checks the challenge, the Origin, the RP ID, the user verification flag, the signature, and that the
	// passkey is the one of the challenge
	if _, err := s.wa.ValidateLogin(o, *data, a); err != nil || !bytes.Equal(a.RawID, o.cred.ID) {
		s.cfg.Log.Warn("refused to open a terminal", "reason", "verify", "err", err)
		return ErrVerify
	}
	if s.locked(ctx) {
		return ErrLocked
	}
	return ""
}

// run opens the terminal and carries its bytes until one side ends.
func (s *Service) run(ctx context.Context, c net.Conn, passkey string, size Size) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var once sync.Once
	reason := "" // "": the gateway went away
	ss := &session{passkey: passkey, end: func(r string) { once.Do(func() { reason = r; cancel() }) }}
	s.mu.Lock()
	if len(s.open) >= maxOpen {
		s.mu.Unlock()
		_ = writeJSON(c, frameReply, Reply{Error: ErrTooMany})
		return
	}
	s.open[ss] = struct{}{}
	s.mu.Unlock()
	s.changed()
	defer func() {
		s.mu.Lock()
		delete(s.open, ss)
		s.mu.Unlock()
		s.changed()
	}()

	t, resumed, err := s.cfg.Starter.Start(size)
	if err != nil {
		s.cfg.Log.Error("cannot start the terminal", "err", err)
		_ = writeJSON(c, frameReply, Reply{Error: ErrStart})
		return
	}
	if err := writeJSON(c, frameReply, Reply{Resumed: resumed, Keeps: s.cfg.Starter.Keeps()}); err != nil {
		_ = t.Close()
		return
	}
	s.cfg.Log.Info("terminal opened", "resumed", resumed)

	var wg sync.WaitGroup
	// The output. A gateway that does not read stops the reading here, and with it the program in the terminal
	wg.Go(func() {
		b := make([]byte, MaxChunk)
		for {
			n, err := t.Read(b)
			if n > 0 {
				if writeFrame(c, frameData, b[:n]) != nil {
					ss.end("")
					return
				}
			}
			if err != nil {
				ss.end(EndExited)
				return
			}
		}
	})
	wg.Go(func() {
		for {
			typ, p, err := readFrame(c)
			switch {
			case err != nil:
				ss.end("")
				return
			case typ == frameData:
				if _, err := t.Write(p); err != nil {
					ss.end(EndExited)
					return
				}
			case typ == frameResize:
				var z Size
				if json.Unmarshal(p, &z) == nil && z.Valid() {
					_ = t.Resize(z)
				}
			default:
				ss.end("")
				return
			}
		}
	})
	wg.Go(func() { s.watch(ctx, ss) })
	<-ctx.Done()
	ss.end(EndStopped) // the service is stopping, unless there was a reason already
	_ = t.Close()
	if reason != "" {
		_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		// Only when no output is being written; otherwise the closed connection has to do
		_ = writeJSON(c, frameEnd, End{Reason: reason})
	}
	_ = c.Close()
	wg.Wait()
	s.cfg.Log.Info("terminal disconnected", "reason", orDefault(reason, "gateway_disconnected"))
}

// watch ends the session when it would not be allowed to start any more.
func (s *Service) watch(ctx context.Context, ss *session) {
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if _, ok, err := s.allowed(ss.passkey); err != nil || !ok {
				ss.end(EndRevoked)
				return
			}
			if s.locked(ctx) && ctx.Err() == nil {
				ss.end(EndLocked)
				return
			}
		}
	}
}

// changed shows the number of open terminals on the desktop.
func (s *Service) changed() {
	if s.cfg.Notify == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Notify(len(s.open))
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// errUnsupported is returned where terminals cannot be opened.
var errUnsupported = errors.New("terminals are not supported on this system yet")
