// Package h264 checks the H.264 access units that y2-wincap writes (Annex-B byte stream, one access unit per frame).
// y2-wincap is native code, so its output is not trusted: every access unit is checked before it is sent to the
// gateway (the same rules as helper-linux applies to y2-capture).
package h264

import (
	"errors"
	"fmt"
)

// MaxAU is the largest access unit accepted (the same as y2-capture's Y2_AU_MAX and helper-linux's h264.MaxAU; well
// below the IPC limit of 8 MiB).
const MaxAU = 4 << 20

// ErrBadAU means an access unit is malformed.
var ErrBadAU = errors.New("invalid H.264 access unit")

// Check validates one access unit: 1..MaxAU bytes, starting with a start code (00 00 01 or 00 00 00 01), every NAL
// unit non-empty with forbidden_zero_bit 0, and at least one slice (NAL type 1 or 5).
func Check(au []byte) error {
	if len(au) == 0 || len(au) > MaxAU {
		return fmt.Errorf("%w: length %d", ErrBadAU, len(au))
	}
	if startLen(au, 0) == 0 {
		return fmt.Errorf("%w: no start code at the beginning", ErrBadAU)
	}
	slice := false
	nals := 0
	for i := 0; i < len(au); {
		n := startLen(au, i)
		if n == 0 {
			i++
			continue
		}
		h := i + n
		if h >= len(au) || startLen(au, h) != 0 {
			return fmt.Errorf("%w: empty NAL unit", ErrBadAU)
		}
		if au[h]&0x80 != 0 {
			return fmt.Errorf("%w: forbidden_zero_bit set", ErrBadAU)
		}
		switch au[h] & 0x1f {
		case 1, 5:
			slice = true
		}
		nals++
		i = h + 1
	}
	if !slice {
		return fmt.Errorf("%w: no slice in %d NAL units", ErrBadAU, nals)
	}
	return nil
}

// startLen returns 3 or 4 if a start code begins at i (00 00 01 or 00 00 00 01), otherwise 0.
func startLen(b []byte, i int) int {
	if i+3 <= len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
		return 3
	}
	if i+4 <= len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 {
		return 4
	}
	return 0
}

// HasIDR reports whether the access unit contains an IDR slice (NAL type 5).
func HasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == 5 {
				return true
			}
			i += 2
		}
	}
	return false
}

// HasParameterSets reports whether the access unit contains both an SPS (7) and a PPS (8).
func HasParameterSets(au []byte) bool {
	var sps, pps bool
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			switch au[i+3] & 0x1f {
			case 7:
				sps = true
			case 8:
				pps = true
			}
			i += 2
		}
	}
	return sps && pps
}
