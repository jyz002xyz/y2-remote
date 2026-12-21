package launcher

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

type pumped struct {
	line string
	warn bool
}

func runPump(t *testing.T, input string, clock func() time.Time) []pumped {
	t.Helper()
	var got []pumped
	Pump(strings.NewReader(input), "role=secure ", func(l string, w bool) { got = append(got, pumped{l, w}) }, clock)
	return got
}

func TestPumpPrefixAndLevel(t *testing.T) {
	now := time.Unix(0, 0)
	got := runPump(t, "level=INFO msg=a\r\n\nlevel=WARN msg=b\nlevel=ERROR msg=c\n", func() time.Time { return now })
	want := []pumped{{"role=secure level=INFO msg=a", false}, {"role=secure level=WARN msg=b", true}, {"role=secure level=ERROR msg=c", true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestPumpBound(t *testing.T) {
	now := time.Unix(0, 0)
	var b strings.Builder
	for i := 0; i < PumpBurst+5; i++ {
		fmt.Fprintf(&b, "level=INFO msg=line%d\n", i)
	}
	b.WriteString("level=INFO msg=later\n")
	calls := 0
	clock := func() time.Time {
		calls++
		if calls > PumpBurst+5 { // the last line comes in the next window
			return now.Add(PumpWindow)
		}
		return now
	}
	got := runPump(t, b.String(), clock)
	if len(got) != PumpBurst+2 {
		t.Fatalf("got %d lines, want %d", len(got), PumpBurst+2)
	}
	if got[PumpBurst].line != `role=secure level=WARN msg="helper log lines dropped (too many)" dropped=5` || !got[PumpBurst].warn {
		t.Fatalf("drop record = %+v", got[PumpBurst])
	}
	if got[PumpBurst+1].line != "role=secure level=INFO msg=later" {
		t.Fatalf("line after the window = %+v", got[PumpBurst+1])
	}

	// lines dropped at the end are reported when the input ends
	b.Reset()
	for i := 0; i < PumpBurst+2; i++ {
		b.WriteString("level=INFO msg=x\n")
	}
	got = runPump(t, b.String(), func() time.Time { return now })
	if last := got[len(got)-1]; !strings.Contains(last.line, "dropped=2") {
		t.Fatalf("last = %+v", last)
	}
}

func TestPumpLongLine(t *testing.T) {
	now := time.Unix(0, 0)
	long := "level=INFO msg=" + strings.Repeat("あ", PumpMaxLine)
	got := runPump(t, long+"\n", func() time.Time { return now })
	if len(got) != 1 || len(got[0].line) > len("role=secure ")+PumpMaxLine+len("…") || !strings.HasSuffix(got[0].line, "…") {
		t.Fatalf("long line: %d bytes", len(got[0].line))
	}
}
