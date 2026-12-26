package launcher

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"
	"unicode/utf8"
)

// The launcher passes each helper's standard error to the Windows Event Log (source y2-remote-helper), one record per
// line, so that the helpers' logs are kept (they were discarded before). The helpers write slog text records that carry
// only what they log elsewhere (key=value; never typed text, clipboard content or secrets). The volume is bounded: at
// most PumpBurst lines per PumpWindow per helper; the lines over the bound are counted and the count is written once
// the next window starts.

const (
	// PumpWindow and PumpBurst bound the lines written per helper (60 lines every 10 seconds)
	PumpWindow = 10 * time.Second
	PumpBurst  = 60
	// PumpMaxLine is the longest line written (in bytes; longer lines are cut at a character boundary)
	PumpMaxLine = 2000
)

// Sink receives the lines to write. warn is true for records at level WARN or ERROR.
type Sink func(line string, warn bool)

// Pump reads lines from r until it ends and passes them to sink with prefix (e.g. "role=secure session=1 ")
// prepended, within the bound above. now is the clock (time.Now outside tests). The length of a line does not matter:
// what is over PumpMaxLine is read and dropped.
func Pump(r io.Reader, prefix string, sink Sink, now func() time.Time) {
	br := bufio.NewReaderSize(r, 2*PumpMaxLine)
	var start time.Time
	n, dropped := 0, 0
	for {
		text, err := readLine(br)
		if err != nil && text == "" {
			if !errors.Is(err, io.EOF) && !errors.Is(err, fs.ErrClosed) {
				defer sink(fmt.Sprintf("%slevel=WARN msg=\"cannot read the helper's log any more\" err=%q", prefix, err), true)
			}
			break
		}
		t := now()
		if start.IsZero() || t.Sub(start) >= PumpWindow {
			if dropped > 0 {
				sink(fmt.Sprintf("%slevel=WARN msg=\"helper log lines dropped (too many)\" dropped=%d", prefix, dropped), true)
			}
			start, n, dropped = t, 0, 0
		}
		if n >= PumpBurst {
			dropped++
			continue
		}
		n++
		line := cutLine(strings.TrimRight(text, "\r\n"))
		if line == "" {
			continue
		}
		sink(prefix+line, strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR"))
	}
	if dropped > 0 {
		sink(fmt.Sprintf("%slevel=WARN msg=\"helper log lines dropped (too many)\" dropped=%d", prefix, dropped), true)
	}
}

// readLine returns the next line with its end, or what fits in the buffer of a longer one, whose rest is skipped.
func readLine(br *bufio.Reader) (string, error) {
	b, err := br.ReadSlice('\n')
	s := string(b)
	for errors.Is(err, bufio.ErrBufferFull) {
		_, err = br.ReadSlice('\n')
	}
	return s, err
}

// cutLine shortens s to at most PumpMaxLine bytes without splitting a character.
func cutLine(s string) string {
	if len(s) <= PumpMaxLine {
		return s
	}
	s = s[:PumpMaxLine]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "…"
}
