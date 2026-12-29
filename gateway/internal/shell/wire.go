// Package shell is the terminal of y2-remote (docs/TERMINAL.md): the service that opens shells for devices
// (cmd/gateway/shell.go), and the gateway's connection to it.
//
// The service is a process of its own. It decides by itself whether a terminal is opened: it makes the challenge,
// checks the signature of the passkey, looks up whether that passkey may open terminals, and whether the desktop is
// locked. The gateway only carries bytes. So a gap in the gateway's login does not open a terminal.
package shell

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// The connection between the gateway and the service carries frames: type (1 byte), length (4 bytes, big endian),
// payload. There is one connection for each terminal.
const (
	frameRequest = 'Q' // gateway -> service: Request
	frameReply   = 'R' // service -> gateway: Reply (one for each request)
	frameData    = 'D' // both ways, after the terminal was opened: bytes of the terminal
	frameResize  = 'S' // gateway -> service: Size
	frameEnd     = 'E' // service -> gateway: End; nothing follows
)

const (
	// MaxChunk is the largest frameData.
	MaxChunk = 16 << 10
	maxFrame = 64 << 10
)

// Request is what the gateway asks.
type Request struct {
	Cmd string `json:"cmd"` // begin, open; from y2-remotectl: status, close (disconnects all terminals)
	// begin: the passkey of the login session
	Passkey string `json:"passkey,omitempty"`
	// open: the answer of the passkey to the challenge, and the size of the terminal
	Assertion json.RawMessage `json:"assertion,omitempty"`
	Size
}

// Reply answers a Request.
type Reply struct {
	Error   string          `json:"error,omitempty"`   // one of the Err* codes
	Options json.RawMessage `json:"options,omitempty"` // begin: for navigator.credentials.get
	// open
	Resumed bool `json:"resumed,omitempty"` // the terminal was there already
	Keeps   bool `json:"keeps,omitempty"`   // the terminal goes on after a disconnection (tmux)
	// status
	Open       int    `json:"open,omitempty"` // how many terminals are open
	RPID       string `json:"rp_id,omitempty"`
	CredDir    string `json:"cred_dir,omitempty"`
	WhenLocked bool   `json:"when_locked,omitempty"`
}

// Codes of Reply.Error
const (
	ErrNotAllowed  = "not_allowed" // this passkey may not open terminals
	ErrLocked      = "locked"      // the desktop is locked (or that cannot be found out)
	ErrVerify      = "verify"      // the passkey did not answer the challenge, or too late
	ErrTooMany     = "too_many"    // too many terminals are open
	ErrStart       = "start"       // the shell could not be started
	ErrBadRequest  = "bad_request" // the request makes no sense
	ErrUnavailable = "unavailable" // the service is not running (made by the gateway)
	ErrInternal    = "internal"    // something is wrong on the host; see its log
)

// Size is the size of the terminal in characters.
type Size struct {
	Cols int `json:"cols,omitempty"`
	Rows int `json:"rows,omitempty"`
}

// Valid reports whether the size is a sensible one.
func (s Size) Valid() bool { return s.Cols >= 2 && s.Cols <= 1000 && s.Rows >= 1 && s.Rows <= 500 }

// End says why the terminal is no longer connected.
type End struct {
	Reason string `json:"reason"` // one of the End* values
}

// Reasons of End
const (
	EndExited  = "exited"      // the shell ended
	EndLocked  = "locked"      // the desktop was locked
	EndRevoked = "not_allowed" // the passkey was deleted or may not open terminals any more
	EndHost    = "closed_on_host"
	EndStopped = "service_stopped"
)

func writeFrame(w io.Writer, typ byte, p []byte) error {
	if len(p) > maxFrame {
		return errors.New("frame too large")
	}
	b := make([]byte, 5, 5+len(p))
	b[0] = typ
	binary.BigEndian.PutUint32(b[1:], uint32(len(p)))
	_, err := w.Write(append(b, p...))
	return err
}

func writeJSON(w io.Writer, typ byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFrame(w, typ, b)
}

func readFrame(r io.Reader) (typ byte, p []byte, err error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame too large (%d bytes)", n)
	}
	p = make([]byte, n)
	_, err = io.ReadFull(r, p)
	return h[0], p, err
}
