package ipc

import (
	"encoding/binary"
	"fmt"
	"io"
)

// Encode validates a Message and encodes it into a frame (4-byte big-endian length + 1-byte type + payload).
func Encode(m Message) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, fmt.Errorf("cannot send %s: %w", m.Type(), err)
	}
	buf := make([]byte, HeaderSize, 64)
	buf[4] = byte(m.Type())
	buf, err := m.appendPayload(buf)
	if err != nil {
		return nil, err
	}
	n := len(buf) - 4 // type + payload
	if n > MaxFrameLength {
		return nil, ErrFrameTooLarge
	}
	binary.BigEndian.PutUint32(buf[:4], uint32(n))
	return buf, nil
}

// WriteMessage writes a Message to w as one frame. Serializing concurrent writes is the caller's responsibility.
func WriteMessage(w io.Writer, m Message) error {
	b, err := Encode(m)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// Reader reads frames from a stream and decodes them into Messages.
type Reader struct {
	r   io.Reader
	hdr [HeaderSize]byte
	// started is called when the first bytes of a frame have arrived, finished when the whole frame has been read
	// (nil: not called). Conn limits the time a started frame may take with them
	started, finished func()
}

// NewReader returns a Reader that reads from r.
func NewReader(r io.Reader) *Reader { return &Reader{r: r} }

// ReadMessage reads the next message.
// An oversized length, an unknown type, invalid content or a truncated frame are all errors, and the caller
// closes the connection.
// Oversized lengths and unknown types are detected before reading the payload (no huge allocations).
// The bytes referenced by the returned Message are freshly allocated on each call.
func (rd *Reader) ReadMessage() (Message, error) {
	got, err := io.ReadAtLeast(rd.r, rd.hdr[:], 1)
	if err != nil {
		return nil, err // io.EOF is a normal end at a frame boundary
	}
	if rd.started != nil {
		rd.started()
	}
	if _, err := io.ReadFull(rd.r, rd.hdr[got:]); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("ipc: connection closed in the middle of a header: %w", err)
	}
	n := binary.BigEndian.Uint32(rd.hdr[:4])
	t := MsgType(rd.hdr[4])
	if n == 0 {
		return nil, ErrEmptyFrame
	}
	if n > MaxFrameLength {
		return nil, fmt.Errorf("%w (%d bytes)", ErrFrameTooLarge, n)
	}
	if t < typeMin || t > typeMax {
		return nil, fmt.Errorf("%w (0x%02x)", ErrUnknownType, uint8(t))
	}
	payload := make([]byte, n-1)
	if _, err := io.ReadFull(rd.r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, fmt.Errorf("ipc: connection closed in the middle of the %s payload: %w", t, err)
	}
	if rd.finished != nil {
		rd.finished()
	}
	m, err := DecodePayload(t, payload)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t, err)
	}
	return m, nil
}
