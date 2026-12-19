// Package h264 splits an H.264 Annex-B byte stream into access units (one frame each).
//
// To avoid depending on whether the encoder emits AUDs, either of the following is treated as the start of a new
// access unit (a simplification of "detection of the first VCL NAL unit" in ITU-T H.264 7.4.1.2.3):
//   - the previous access unit has a slice, and an AUD (9), SPS (7), PPS (8) or SEI (6) arrives
//   - the previous access unit has a slice, and a slice (1 or 5) with first_mb_in_slice 0 arrives
//
// An access unit is complete when the start of the next one is seen (a delay of one frame). The video flows at a
// constant fps (videorate), so the delay stays within one frame interval (33 ms at 30 fps).
package h264

// Access units larger than MaxAU are dropped as abnormal (well below the IPC limit of 8 MiB).
const MaxAU = 4 << 20

// Splitter passes the bytes received with Push to emit one access unit at a time.
type Splitter struct {
	buf      []byte
	scan     int  // position from which to search for the next start code
	hasSlice bool // whether the access unit starting at the beginning of buf contains a slice
	dropped  int
}

// Dropped is the number of access units dropped for being too large.
func (s *Splitter) Dropped() int { return s.dropped }

// Push appends data and passes completed access units to emit in order (the caller may own the slices passed).
func (s *Splitter) Push(data []byte, emit func(au []byte)) {
	s.buf = append(s.buf, data...)
	for {
		i := startCode(s.buf, s.scan)
		if i < 0 || i+4 >= len(s.buf) {
			// Wait until the NAL header and the first byte of the slice (first_mb_in_slice) are available
			if i < 0 {
				s.scan = max(len(s.buf)-3, 0)
			} else {
				s.scan = i
			}
			break
		}
		start := i
		if start > 0 && s.buf[start-1] == 0 {
			start-- // 4-byte start code
		}
		typ := s.buf[i+3] & 0x1f
		slice := typ == 1 || typ == 5
		boundary := false
		if s.hasSlice {
			switch {
			case typ == 9 || typ == 7 || typ == 8 || typ == 6:
				boundary = true
			case slice && s.buf[i+4]&0x80 != 0: // if first_mb_in_slice (ue(v)) is 0, the first bit is 1
				boundary = true
			}
		}
		if boundary && start > 0 {
			au := make([]byte, start)
			copy(au, s.buf[:start])
			if len(au) <= MaxAU {
				emit(au)
			} else {
				s.dropped++
			}
			s.buf = append(s.buf[:0], s.buf[start:]...)
			i -= start
			s.hasSlice = false
		}
		if slice {
			s.hasSlice = true
		}
		s.scan = i + 3
	}
	if len(s.buf) > MaxAU {
		s.buf, s.scan, s.hasSlice = s.buf[:0], 0, false
		s.dropped++
	}
}

// Flush passes the remaining access unit (end of stream).
func (s *Splitter) Flush(emit func(au []byte)) {
	if s.hasSlice && len(s.buf) > 0 {
		au := make([]byte, len(s.buf))
		copy(au, s.buf)
		emit(au)
	}
	s.buf, s.scan, s.hasSlice = s.buf[:0], 0, false
}

// startCode returns the position of the first 00 00 01 at or after from, or -1 if none.
func startCode(b []byte, from int) int {
	for i := from; i+2 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			return i
		}
	}
	return -1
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
