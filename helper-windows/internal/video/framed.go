// Package video runs y2-wincap (capture-win/: DXGI Desktop Duplication + Media Foundation H.264) and turns its output
// into frames for the gateway. y2-wincap is native code, so everything it writes is checked here before use.
package video

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/h264"
)

// y2-wincap writes each access unit to its standard output with the 16-byte header that y2-capture uses with --framed
// on Linux (capture/frame.h, helper-linux/internal/video/framed.go):
//
//	"Y2AU" (4 bytes), length (u32, big endian), PTS (u64, microseconds, big endian; all bits set if unknown)
const (
	framedHeader  = 16
	framedPTSNone = ^uint64(0)
)

var framedMagic = [4]byte{'Y', '2', 'A', 'U'}

// ErrFramed means the output is corrupt (wrong magic, a length of 0 or above the limit, or an access unit that is not
// valid Annex-B).
var ErrFramed = errors.New("invalid y2-wincap output")

// readFramed reads one access unit and checks it. pts is framedPTSNone if unknown.
// The end (io.EOF, or io.ErrUnexpectedEOF if cut off midway) and format errors (ErrFramed) are returned as errors.
func readFramed(r io.Reader, hdr []byte) (au []byte, pts uint64, err error) {
	if _, err := io.ReadFull(r, hdr[:framedHeader]); err != nil {
		return nil, 0, err
	}
	if [4]byte(hdr[:4]) != framedMagic {
		return nil, 0, fmt.Errorf("%w (magic %x)", ErrFramed, hdr[:4])
	}
	n := binary.BigEndian.Uint32(hdr[4:8])
	if n == 0 || n > h264.MaxAU {
		return nil, 0, fmt.Errorf("%w (length %d)", ErrFramed, n)
	}
	pts = binary.BigEndian.Uint64(hdr[8:16])
	au = make([]byte, n)
	if _, err := io.ReadFull(r, au); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, 0, err
	}
	if err := h264.Check(au); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrFramed, err)
	}
	return au, pts, nil
}

// Frame is one encoded frame for VIDEO_FRAME.
type Frame struct {
	Data     []byte
	Keyframe bool
	PTSMicro uint64
}

// ptsMapper makes presentation times monotonic: y2-wincap's PTS (microseconds from its start) is used when present,
// otherwise the elapsed time; a value that goes backwards is replaced by the previous one plus 1.
type ptsMapper struct {
	last uint64
	have bool
}

func (p *ptsMapper) next(src, elapsed uint64) uint64 {
	v := src
	if src == framedPTSNone || src > 1<<62 {
		v = elapsed
	}
	if p.have && v <= p.last {
		v = p.last + 1
	}
	p.last, p.have = v, true
	return v
}

// Pump reads access units from r until it ends or out fails, and passes them to out as frames. elapsed returns the
// time since the capture started (microseconds), used when y2-wincap gives no PTS. It returns the number of frames and
// the reason it stopped (io.EOF at a clean end).
func Pump(r io.Reader, elapsed func() uint64, out func(Frame) error) (int, error) {
	hdr := make([]byte, framedHeader)
	var pm ptsMapper
	n := 0
	for {
		au, pts, err := readFramed(r, hdr)
		if err != nil {
			return n, err
		}
		if err := out(Frame{Data: au, Keyframe: h264.HasIDR(au), PTSMicro: pm.next(pts, elapsed())}); err != nil {
			return n, &OutError{err}
		}
		n++
	}
}

// OutError wraps a failure of the frame consumer (the IPC connection), as opposed to a failure of y2-wincap.
type OutError struct{ Err error }

func (e *OutError) Error() string { return "sending frames: " + e.Err.Error() }
func (e *OutError) Unwrap() error { return e.Err }
