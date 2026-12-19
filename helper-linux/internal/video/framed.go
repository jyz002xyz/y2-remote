package video

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
)

// y2-capture's --framed output (plan R of 2026-12-16). Each access unit is a 16-byte header followed by its payload.
//
//	"Y2AU" (4 bytes), length (u32, big endian), PTS (u64, microseconds, big endian; all bits set if unknown)
//
// With the fdsink byte stream, the end of the current access unit is not known until the start of the next one
// arrives, so when the screen stops changing the last access unit cannot be delivered until the next resend. Reading
// the length from the header completes it immediately.
const (
	framedHeader  = 16
	framedPTSNone = ^uint64(0)
)

var framedMagic = [4]byte{'Y', '2', 'A', 'U'}

// ErrFramed means the --framed output is corrupt (wrong magic, or a length of 0 or above the limit).
var ErrFramed = errors.New("invalid y2-capture output format")

// readFramed reads one access unit. pts is framedPTSNone if unknown.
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
	return au, pts, nil
}
