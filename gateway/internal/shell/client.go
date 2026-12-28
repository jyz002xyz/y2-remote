package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Conn is a connection to the service, for one terminal.
type Conn struct{ c net.Conn }

// Dial connects to the service at path, which must run as the same user.
func Dial(path string) (*Conn, error) {
	c, err := ipc.DialSameUser(path)
	if err != nil {
		return nil, err
	}
	return &Conn{c}, nil
}

// Close closes the connection, and with it the terminal's.
func (c *Conn) Close() { _ = c.c.Close() }

// Ask sends a request and waits for the reply.
func (c *Conn) Ask(q Request) (Reply, error) {
	_ = c.c.SetDeadline(time.Now().Add(15 * time.Second))
	defer func() { _ = c.c.SetDeadline(time.Time{}) }()
	if err := writeJSON(c.c, frameRequest, q); err != nil {
		return Reply{}, err
	}
	typ, p, err := readFrame(c.c)
	if err != nil {
		return Reply{}, err
	}
	if typ != frameReply {
		return Reply{}, fmt.Errorf("unexpected frame %q", typ)
	}
	var r Reply
	return r, json.Unmarshal(p, &r)
}

// Read returns output of the opened terminal, or why it ended.
func (c *Conn) Read() (data []byte, end *End, err error) {
	typ, p, err := readFrame(c.c)
	if err != nil {
		return nil, nil, err
	}
	switch typ {
	case frameData:
		return p, nil, nil
	case frameEnd:
		end = &End{}
		return nil, end, json.Unmarshal(p, end)
	}
	return nil, nil, fmt.Errorf("unexpected frame %q", typ)
}

// Write sends input to the opened terminal.
func (c *Conn) Write(p []byte) error {
	for len(p) > 0 {
		n := min(len(p), MaxChunk)
		if err := writeFrame(c.c, frameData, p[:n]); err != nil {
			return err
		}
		p = p[n:]
	}
	return nil
}

// Resize changes the size of the opened terminal.
func (c *Conn) Resize(z Size) error {
	if !z.Valid() {
		return errors.New("invalid size")
	}
	return writeJSON(c.c, frameResize, z)
}

// Call sends one request on a connection of its own (status, close).
func Call(path string, q Request) (Reply, error) {
	c, err := Dial(path)
	if err != nil {
		return Reply{}, err
	}
	defer c.Close()
	return c.Ask(q)
}
