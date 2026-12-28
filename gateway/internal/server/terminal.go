package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
)

// The terminal (docs/TERMINAL.md). The gateway only connects the client's channel to the service that opens terminals
// (internal/shell), which decides by itself whether it does. What goes through is never logged.

// termRequest is a text message from the client.
type termRequest struct {
	Type      string          `json:"type"` // begin, open, resize, close
	Assertion json.RawMessage `json:"assertion,omitempty"`
	shell.Size
}

// termReply is a text message to the client.
type termReply struct {
	Type    string          `json:"type"`              // challenge, opened, error, ended
	Code    string          `json:"code,omitempty"`    // error: shell.Err*, ended: shell.End*
	Options json.RawMessage `json:"options,omitempty"` // challenge
	Resumed bool            `json:"resumed,omitempty"` // opened
	Keeps   bool            `json:"keeps,omitempty"`   // opened
}

// termStopped is the code while screen sharing is stopped on the host: whoever stopped it does not want anybody in.
const termStopped = "stopped"

// Limits on the lines about refused terminals in the audit log, from all sessions together. A page can be refused as
// often as it likes, and must not push the older events out of the log.
const (
	termRefusedBurst  = 20
	termRefusedRate   = 1.0 / 60 // lines per second after that
	termRefusedReport = 10 * time.Minute
)

// refusals counts the refused terminals that are not written one by one.
type refusals struct {
	mu      sync.Mutex
	bucket  *ratelimit.Bucket
	omitted int
}

// allow reports whether the line may be written. If not, it is counted; report gets the number later.
func (r *refusals) allow(report func(omitted int)) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.bucket == nil {
		r.bucket = ratelimit.New(termRefusedRate, termRefusedBurst)
	}
	if r.bucket.Allow() {
		return true
	}
	if r.omitted++; r.omitted == 1 {
		time.AfterFunc(termRefusedReport, func() { r.flush(report) })
	}
	return false
}

func (r *refusals) flush(report func(omitted int)) {
	r.mu.Lock()
	n := r.omitted
	r.omitted = 0
	r.mu.Unlock()
	if n > 0 {
		report(n)
	}
}

type terminal struct {
	s    *Server
	ss   *session
	ch   *rtc.TermChannel
	dial func() (*shell.Conn, error)
	cred string // the passkey of the login session
	rl   *ratelimit.Bucket

	mu     sync.Mutex
	conn   *shell.Conn
	opened bool
	why    string // why it ends, when the gateway ends it
}

// runTerminal serves the terminal's channel of one connection until it closes.
func (s *Server) runTerminal(ss *session, ch *rtc.TermChannel) {
	defer ch.Close()
	sess, ok := s.auth.Sessions.Peek(ss.sid)
	if !ok {
		return
	}
	t := &terminal{s: s, ss: ss, ch: ch, cred: auth.EncodeID(sess.CredID), rl: ratelimit.New(1, 5),
		dial: func() (*shell.Conn, error) { return shell.Dial(s.cfg.ShellSocket) }}
	s.mu.Lock()
	if s.terms == nil {
		s.terms = map[*terminal]struct{}{}
	}
	s.terms[t] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.terms, t)
		s.mu.Unlock()
		t.hangUp()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { // also while a request waits for its reply
		select {
		case <-ch.Done():
			t.hangUp()
		case <-ctx.Done():
		}
	}()
	for {
		m, err := ch.Next()
		if err != nil {
			return
		}
		if !m.Text {
			if c := t.running(); c != nil && c.Write(m.Data) != nil {
				t.hangUp()
			}
			continue // typed before it opened, or after it ended: dropped
		}
		var q termRequest
		dec := json.NewDecoder(bytes.NewReader(m.Data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&q); err != nil {
			ss.log.Warn("invalid message on the terminal channel; closing it")
			return
		}
		switch q.Type {
		case "begin":
			t.begin()
		case "open":
			t.open(q)
		case "resize":
			if c := t.running(); c != nil && q.Size.Valid() {
				_ = c.Resize(q.Size)
			}
		case "close":
			t.hangUp()
		default:
			ss.log.Warn("unknown message on the terminal channel; closing it")
			return
		}
	}
}

func (t *terminal) running() *shell.Conn {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.opened {
		return nil
	}
	return t.conn
}

// hangUp closes the connection to the service. The reader (output) then notices the end of an opened terminal.
func (t *terminal) hangUp() {
	t.mu.Lock()
	c := t.conn
	if !t.opened {
		t.conn = nil
	}
	t.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (t *terminal) reply(r termReply) {
	b, err := json.Marshal(r)
	if err == nil {
		_ = t.ch.Send(rtc.TermMessage{Data: b, Text: true})
	}
}

func (t *terminal) refuse(code string) {
	if t.s.termRefused.allow(func(n int) { t.s.audit.Write("shell_refused", map[string]any{"omitted": n}) }) {
		t.s.audit.Write("shell_refused", map[string]any{"session": audit.Ref(t.ss.sid), "conn": t.ss.conn, "reason": code})
	}
	t.reply(termReply{Type: "error", Code: code})
}

func (t *terminal) begin() {
	if t.running() != nil {
		return
	}
	t.hangUp() // an earlier challenge
	if !t.rl.Allow() {
		t.reply(termReply{Type: "error", Code: shell.ErrTooMany})
		return
	}
	if t.s.stoppedReason() != "" {
		t.refuse(termStopped)
		return
	}
	c, err := t.dial()
	if err != nil {
		t.ss.log.Warn("cannot reach the service for terminals", "err", err)
		t.refuse(shell.ErrUnavailable)
		return
	}
	t.mu.Lock()
	t.conn = c
	t.mu.Unlock()
	select {
	case <-t.ch.Done(): // it closed before there was a connection to hang up
		t.hangUp()
		return
	default:
	}
	r, err := c.Ask(shell.Request{Cmd: "begin", Passkey: t.cred})
	if err != nil || r.Error != "" {
		t.hangUp()
		t.refuse(codeOf(r, err))
		return
	}
	t.reply(termReply{Type: "challenge", Options: r.Options})
}

func codeOf(r shell.Reply, err error) string {
	if err != nil {
		return shell.ErrUnavailable
	}
	return r.Error
}

func (t *terminal) open(q termRequest) {
	t.mu.Lock()
	c, opened := t.conn, t.opened
	t.mu.Unlock()
	if opened {
		return
	}
	if c == nil {
		// Without a challenge there is nothing to refuse. It is not written to the audit log: unlike begin, this is not
		// limited, and a page could push the older entries out
		t.reply(termReply{Type: "error", Code: shell.ErrVerify})
		return
	}
	r, err := c.Ask(shell.Request{Cmd: "open", Assertion: q.Assertion, Size: q.Size})
	if err != nil || r.Error != "" {
		t.hangUp()
		t.refuse(codeOf(r, err))
		return
	}
	t.mu.Lock()
	t.opened, t.why = true, ""
	t.mu.Unlock()
	if t.s.stoppedReason() != "" { // stopped while the passkey was asked for; closeTerminals did not see it as open
		t.stop(termStopped)
	}
	started := time.Now()
	name := "shell_opened"
	if r.Resumed {
		name = "shell_resumed"
	}
	t.s.audit.Write(name, map[string]any{"session": audit.Ref(t.ss.sid), "conn": t.ss.conn})
	t.reply(termReply{Type: "opened", Resumed: r.Resumed, Keeps: r.Keeps})
	go t.output(c, started)
}

// output carries what the terminal prints to the client until it ends.
func (t *terminal) output(c *shell.Conn, started time.Time) {
	reason := "disconnected"
	for {
		data, end, err := c.Read()
		if end != nil && err == nil {
			reason = end.Reason
			break
		}
		if err != nil {
			break
		}
		if err := t.ch.Send(rtc.TermMessage{Data: data}); errors.Is(err, rtc.ErrTermClosed) {
			break
		} else if err != nil {
			t.ss.log.Warn("cannot send the output of the terminal", "err", err)
			break
		}
	}
	c.Close()
	t.mu.Lock()
	if t.why != "" {
		reason = t.why
	}
	t.conn, t.opened = nil, false
	t.mu.Unlock()
	t.s.audit.Write("shell_closed", map[string]any{"session": audit.Ref(t.ss.sid), "conn": t.ss.conn, "reason": reason,
		"duration_s": int(time.Since(started).Seconds())})
	t.reply(termReply{Type: "ended", Code: reason})
}

// stop ends the terminal for a reason of the gateway's.
func (t *terminal) stop(why string) {
	t.mu.Lock()
	t.why = why
	t.mu.Unlock()
	t.hangUp()
}

// closeTerminals disconnects the terminals because screen sharing was stopped on the host.
func (s *Server) closeTerminals(why string) {
	s.mu.Lock()
	var all []*terminal
	for t := range s.terms {
		all = append(all, t)
	}
	s.mu.Unlock()
	for _, t := range all {
		t.stop(why)
	}
}
