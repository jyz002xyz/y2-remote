package ipc

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Conn is an IPC connection that has completed the HELLO exchange. It enforces the direction of messages (the types
// each role may send).
type Conn struct {
	nc     net.Conn
	rd     *Reader
	wmu    sync.Mutex
	local  Hello
	remote Hello

	sendSeq uint64 // guarded by wmu; sequence number of the last input message sent
	recvSeq uint64 // Recv is assumed to be called from a single goroutine

	frameTimeout time.Duration // FrameTimeout (shorter in tests)
}

// Handshake sends the local HELLO, then receives and validates the peer's HELLO.
// A version mismatch, an inconsistent role, or a first message that is not HELLO is an error (the caller closes
// the connection).
func Handshake(nc net.Conn, local Hello, timeout time.Duration) (*Conn, error) {
	local.Version = ProtocolVersion
	if err := local.Validate(); err != nil {
		return nil, err
	}
	c := &Conn{nc: nc, rd: NewReader(nc), local: local}
	if timeout > 0 {
		_ = nc.SetDeadline(time.Now().Add(timeout))
		defer nc.SetDeadline(time.Time{})
	}

	// Both sides send HELLO at the same time, so send concurrently to avoid blocking on a synchronous pipe
	werr := make(chan error, 1)
	go func() { werr <- c.write(&local) }()

	m, err := c.rd.ReadMessage()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrHandshake, err)
	}
	if err := <-werr; err != nil {
		return nil, fmt.Errorf("%w: sending HELLO: %v", ErrHandshake, err)
	}
	h, ok := m.(*Hello)
	if !ok {
		return nil, fmt.Errorf("%w: first message is not HELLO (%s)", ErrHandshake, m.Type())
	}
	if h.Version != ProtocolVersion {
		return nil, fmt.Errorf("%w: protocol version mismatch (peer %d, self %d)", ErrHandshake, h.Version, ProtocolVersion)
	}
	if h.Role == local.Role {
		return nil, fmt.Errorf("%w: peer has the same role as us (%s)", ErrHandshake, h.Role)
	}
	c.remote = *h
	// From here on there is no time limit on waiting for the next message, only on a message that has started
	c.frameTimeout = FrameTimeout
	c.rd.started = func() { _ = nc.SetReadDeadline(time.Now().Add(c.frameTimeout)) }
	c.rd.finished = func() { _ = nc.SetReadDeadline(time.Time{}) }
	return c, nil
}

// Local returns the HELLO we sent.
func (c *Conn) Local() Hello { return c.local }

// Remote returns the HELLO received from the peer.
func (c *Conn) Remote() Hello { return c.remote }

// Send sends m. It returns an error if our role may not send that type. It is safe to call from multiple goroutines.
// Input messages (Sequenced) get a per-connection sequence number (starting at 1) in the order they are written.
// The sequence number field of m is overwritten.
func (c *Conn) Send(m Message) error {
	if err := allowed(c.local.Role, m); err != nil {
		return err
	}
	return c.write(m)
}

func (c *Conn) write(m Message) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	sq, isSeq := m.(Sequenced)
	if isSeq {
		sq.setSeq(c.sendSeq + 1)
	}
	b, err := Encode(m)
	if err != nil {
		return err
	}
	// Do not block the sender indefinitely if the peer is stuck
	_ = c.nc.SetWriteDeadline(time.Now().Add(WriteTimeout))
	if _, err = c.nc.Write(b); err != nil {
		// A partially written frame has corrupted the stream, so close the whole connection
		c.nc.Close()
		return err
	}
	if isSeq {
		c.sendSeq++
	}
	return nil
}

// WriteTimeout is the maximum time allowed for writing one frame. Exceeding it is a write error.
const WriteTimeout = 2 * time.Second

// FrameTimeout is the maximum time from the first byte of a frame until all of it has been read. Exceeding it is a read
// error, so a peer that stops in the middle of a message does not hold the connection forever.
const FrameTimeout = 10 * time.Second

// Recv receives the next message. A type the peer's role may not send, or a second HELLO, is an error.
// If an input message's sequence number is not the previous one + 1 (gap, regression or duplicate), it returns
// ErrSequence.
// Close the connection when an error is returned (nothing invalid is accepted). Call from a single goroutine.
func (c *Conn) Recv() (Message, error) {
	m, err := c.rd.ReadMessage()
	if err != nil {
		return nil, err
	}
	if err := allowed(c.remote.Role, m); err != nil {
		return nil, err
	}
	if sq, ok := m.(Sequenced); ok {
		if sq.SeqNo() != c.recvSeq+1 {
			return nil, fmt.Errorf("%w (%s: expected %d, got %d)", ErrSequence, m.Type(), c.recvSeq+1, sq.SeqNo())
		}
		c.recvSeq++
	}
	return m, nil
}

// Close closes the connection.
func (c *Conn) Close() error { return c.nc.Close() }

// allowed reports whether a sender with the given role may send m.
func allowed(role string, m Message) error {
	t := m.Type()
	if t == TypeHello {
		return fmt.Errorf("%w: HELLO is allowed only once, right after connecting", ErrWrongDirection)
	}
	ok := false
	switch role {
	case RoleHelper:
		switch v := m.(type) {
		case *VideoFrame, *AudioFrame, *CursorShape, *CursorState:
			ok = true
		case *Control:
			ok = v.Kind == CtrlVideoInfo || v.Kind == CtrlInputEcho || v.Kind == CtrlTextMethod || v.Kind == CtrlScrollPref ||
				v.Kind == CtrlCursorMode || v.Kind == CtrlIMEReverted || v.Kind == CtrlInputScene ||
				v.Kind == CtrlSecureInputRefused || v.Kind == CtrlInputCounts || v.Kind == CtrlDesktop ||
				v.Kind == CtrlInputBlocked || v.Kind == CtrlElevatedFront || v.Kind == CtrlCaptureClosed ||
				v.Kind == CtrlTextUndelivered || v.Kind == CtrlSoundState || v.Kind == CtrlNoPicture || v.Kind == CtrlTextField ||
				v.Kind == CtrlNoLock
		case *ClipData:
			ok = true
		case *ClipControl:
			ok = v.Kind != ClipPolicyKind && v.Kind != ClipFetch
		}
	case RoleGateway:
		switch v := m.(type) {
		case *Motion, *Button, *Wheel, *Key, *Text, *ClipData:
			ok = true
		case *Control:
			ok = v.Kind == CtrlKeyframeRequest || v.Kind == CtrlSetVideo || v.Kind == CtrlReleaseAll ||
				v.Kind == CtrlCaptureStart || v.Kind == CtrlCaptureStop || v.Kind == CtrlSetTextMethod ||
				v.Kind == CtrlSetCursorMode || v.Kind == CtrlHostLayout || v.Kind == CtrlInputCountsRequest ||
				v.Kind == CtrlKeySource || v.Kind == CtrlSetSound || v.Kind == CtrlSetScreen || v.Kind == CtrlWatchField
		case *ClipControl:
			ok = v.Kind != ClipAvailable
		}
	}
	if !ok {
		detail := t.String()
		if c, isCtrl := m.(*Control); isCtrl {
			detail += "/" + c.Kind
		}
		return fmt.Errorf("%w: %s cannot be sent by %s", ErrWrongDirection, detail, role)
	}
	return nil
}

// IsClosed reports whether err means the connection has ended (to keep logs quiet).
func IsClosed(err error) bool {
	return errors.Is(err, net.ErrClosed)
}
