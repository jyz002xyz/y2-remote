// Package admin handles the admin Unix socket of a running gateway (issuing enrollment tokens and reading/writing
// settings; see docs/SETTINGS.md).
// The socket is $XDG_RUNTIME_DIR/y2-remote/admin.sock (0600, directory 0700; see ipc.DefaultAdminSocketPath for
// macOS). On Windows it is the named pipe \\.\pipe\y2-remote-admin-<user SID> with a DACL for that user only.
// Both sides check that the other end runs as the same user (the same mechanism as y2-remote/ipc). It also works over
// SSH as the same user.
package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Request is a request from the CLI or GUI (one line of JSON). See chapter 3 of docs/SETTINGS.md.
type Request struct {
	Cmd   string `json:"cmd"` // enroll, status, config_get, config_validate, config_set, config_confirm, config_revert
	Admin bool   `json:"admin,omitempty"`
	First bool   `json:"first,omitempty"` // enroll: an administrator only if it is the first passkey
	Label string `json:"label,omitempty"`
	// By is the caller's name recorded in the audit log (y2-remotectl, y2-remote-settings)
	By        string   `json:"by,omitempty"`
	Changes   []Change `json:"changes,omitempty"`
	RestartOK bool     `json:"restart_ok,omitempty"`
}

// Change is a change to one setting. Reset restores the default (the value from the lower layer).
// List settings are comma-separated.
type Change struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Reset bool   `json:"reset,omitempty"`
}

// Response is a response from the gateway (one line of JSON).
type Response struct {
	Error   string    `json:"error,omitempty"`
	Code    string    `json:"code,omitempty"` // error kind (invalid, restart_required, busy, no_trial, not_writable, locked)
	Token   string    `json:"token,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	URLs    []string  `json:"urls,omitempty"`
	RPID    string    `json:"rp_id,omitempty"`
	Admin   bool      `json:"admin,omitempty"`
	Label   string    `json:"label,omitempty"`

	Status *Status `json:"status,omitempty"`
	Items  []Item  `json:"items,omitempty"`
	Result *Result `json:"result,omitempty"`

	// After is called after the response has been written (e.g. a restart). Not sent
	After func() `json:"-"`
}

// Item is one setting (config_get).
type Item struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"` // server, client
	Type    string   `json:"type"` // addr, ip, port, dns, string, list, path, duration, bool, enum
	Value   string   `json:"value"`
	Default string   `json:"default"`
	Source  string   `json:"source"` // default, system, user, file, command-line
	Restart bool     `json:"restart"`
	Locked  bool     `json:"locked"`
	Choices []string `json:"choices,omitempty"`
	Min     string   `json:"min,omitempty"`
	Max     string   `json:"max,omitempty"`
	Label   string   `json:"label"` // display name
}

// Result is the result of validation or a change (config_validate, config_set).
type Result struct {
	OK           bool          `json:"ok"`
	Errors       []FieldError  `json:"errors,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
	Restart      bool          `json:"restart"`
	Changes      []ValueChange `json:"changes,omitempty"`
	Applied      bool          `json:"applied,omitempty"`
	TrialSeconds int           `json:"trial_seconds,omitempty"`
}

// FieldError is an error for one setting (an empty Key means an error spanning several settings).
type FieldError struct {
	Key     string `json:"key,omitempty"`
	Message string `json:"message"`
}

// ValueChange holds the values before and after a change.
type ValueChange struct {
	Key string `json:"key"`
	Old string `json:"old"`
	New string `json:"new"`
}

// Status is the gateway's state (status).
type Status struct {
	Version     string    `json:"version"`
	PID         int       `json:"pid"`
	Started     time.Time `json:"started"`
	URLs        []string  `json:"urls"`
	Clients     int       `json:"clients"`
	Passkeys    int       `json:"passkeys"` // registered for the RP ID in use
	Helper      bool      `json:"helper"`
	Sound       bool      `json:"sound,omitempty"` // a device receives the sound of the host now
	ConfigFile  string    `json:"config_file,omitempty"`
	Writable    bool      `json:"writable"`
	Trial       *Trial    `json:"trial,omitempty"`
	Last        *Last     `json:"last,omitempty"`
	TrialPeriod int       `json:"trial_period_s"`
	// Network is the allowed VPN network if the gateway listens on one; NetworkState is "open", or why it is closed
	Network      string `json:"network,omitempty"`
	NetworkState string `json:"network_state,omitempty"`
	// TailnetState is likewise that of Tailscale, if the gateway listens on Tailscale and on an allowed network
	TailnetState string `json:"tailnet_state,omitempty"`
}

// Trial is the state while waiting for confirmation.
type Trial struct {
	Phase       string        `json:"phase"` // applying, trial
	Deadline    time.Time     `json:"deadline,omitzero"`
	RemainingMS int64         `json:"remaining_ms"`
	Changes     []ValueChange `json:"changes"`
	// RevertFailed is true while the previous settings could not be restored (the gateway tries again)
	RevertFailed bool `json:"revert_failed,omitempty"`
}

// Last is the result of the last confirmation or revert.
type Last struct {
	Result string    `json:"result"` // confirmed, reverted, edited (not reverted: the file was edited after the change)
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at"`
}

// EnrollFunc issues an enrollment token.
type EnrollFunc func(admin, first bool, label string) (Response, error)

// HandlerFunc handles requests other than enroll (settings; gateway/internal/settings).
// If nil, such requests are refused as unknown commands.
type HandlerFunc func(req Request) Response

const (
	maxRequest = 4 << 10
	ioTimeout  = 5 * time.Second
	// acceptRetry is the pause after an accept error that is not a rejected peer
	acceptRetry = 250 * time.Millisecond
)

// Server listens on the admin socket.
type Server struct {
	l      net.Listener
	enroll EnrollFunc
	log    *slog.Logger

	mu    sync.Mutex
	other HandlerFunc
}

// Listen listens on path (directory 0700, socket 0600; a stale socket that does not respond is removed). On Windows
// path is the admin pipe of the current user (ipc.DefaultAdminSocketPath), open to that user only.
func Listen(path string, enroll EnrollFunc, log *slog.Logger) (*Server, error) {
	l, err := ipc.ListenSameUser(path)
	if err != nil {
		return nil, fmt.Errorf("admin socket: %w", err)
	}
	return &Server{l: l, enroll: enroll, log: log}, nil
}

// SetHandler sets the handler for requests other than enroll.
func (s *Server) SetHandler(h HandlerFunc) {
	s.mu.Lock()
	s.other = h
	s.mu.Unlock()
}

// Serve handles requests until ctx is done.
func (s *Server) Serve(ctx context.Context) {
	stop := context.AfterFunc(ctx, func() { s.l.Close() })
	defer stop()
	failing := false
	for {
		c, err := ipc.AcceptSameUser(s.l)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			if ipc.IsPeerRejected(err) {
				s.log.Warn("rejected a connection to the admin socket", "err", err)
			} else {
				// not a rejected peer but a failing listener (on Windows: another program holds the pipe name); do not
				// spin, and say it once until it works again
				if !failing {
					s.log.Error("cannot listen on the admin socket; y2-remotectl does not work until it can (still trying)", "err", err)
				}
				failing = true
				select {
				case <-ctx.Done():
					return
				case <-time.After(acceptRetry):
				}
			}
			continue
		}
		if failing {
			failing = false
			s.log.Info("listening on the admin socket again")
		}
		go s.handle(c)
	}
}

// Close closes the listener.
func (s *Server) Close() error { return s.l.Close() }

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	var req Request
	resp := func() Response {
		line, err := bufio.NewReader(&limited{r: c, n: maxRequest}).ReadBytes('\n')
		if err != nil {
			return Response{Error: "cannot read the request"}
		}
		if err := strictUnmarshal(line, &req); err != nil {
			return Response{Error: "cannot parse the request"}
		}
		if req.By != "" && !validBy(req.By) {
			return Response{Error: "by must be at most 32 characters of lowercase letters, digits and -", Code: "invalid"}
		}
		if req.Cmd == "enroll" {
			r, err := s.enroll(req.Admin, req.First, req.Label)
			if err != nil {
				return Response{Error: err.Error()}
			}
			s.log.Info("enrollment token issued (admin socket)", "admin", r.Admin, "label", req.Label, "expires", r.Expires.Format(time.TimeOnly))
			return r
		}
		s.mu.Lock()
		h := s.other
		s.mu.Unlock()
		if h != nil {
			return h(req)
		}
		return Response{Error: fmt.Sprintf("unknown command %q", req.Cmd)}
	}()
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
	if resp.After != nil {
		c.Close()
		resp.After()
	}
}

func validBy(s string) bool {
	if len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// Enroll asks the admin socket, from the CLI side, to issue an enrollment token.
func Enroll(path string, isAdmin, first bool, label string) (Response, error) {
	return Call(path, Request{Cmd: "enroll", Admin: isAdmin, First: first, Label: label})
}

// ErrUnavailable means the admin socket cannot be reached (the gateway is not running).
var ErrUnavailable = errors.New("cannot connect to the gateway")

// ErrDenied means this user may not use the admin socket (a gateway may be running). The gateway service on Windows
// admits only programs run as administrator.
var ErrDenied = errors.New("this user may not manage the gateway; on Windows, run this from a terminal opened as administrator")

// Call sends a request to the admin socket and returns the response. If the response has Error, it also returns
// an error with that text (along with the response).
func Call(path string, req Request) (Response, error) {
	c, err := ipc.DialSameUser(path)
	if err != nil && errors.Is(err, os.ErrPermission) {
		return Response{}, fmt.Errorf("%w (admin socket %s): %w", ErrDenied, path, err)
	}
	if err != nil {
		return Response{}, fmt.Errorf("%w (admin socket %s; is the gateway running?): %w", ErrUnavailable, path, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return Response{}, err
	}
	line, err := bufio.NewReader(&limited{r: c, n: 64 << 10}).ReadBytes('\n')
	if err != nil {
		return Response{}, fmt.Errorf("cannot read the response: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

type limited struct {
	r io.Reader
	n int
}

func (l *limited) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("request too large")
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= n
	return n, err
}

func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("unexpected trailing data")
	}
	return nil
}
