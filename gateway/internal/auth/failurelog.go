package auth

import (
	"cmp"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
)

// Limits on the lines written about failures, from all sources together. Anyone who reaches the login page can cause
// failures, and the audit log keeps a limited size: at this rate it takes weeks of failures to push out older events.
// Successful logins, enrollments and admin operations are not limited.
const (
	failureLogBurst  = 100
	failureLogRate   = 1.0 / 60 // lines per second after that
	failureLogReport = 10 * time.Minute
	failureLogMost   = 5 // sources named in a report
)

// failureLog decides which failures are written one by one, and counts the others.
type failureLog struct {
	bucket *ratelimit.Bucket
	// report is called failureLogReport after the first omitted line, and by flush: the number of failures omitted, the
	// number of their sources, and the failures of the sources with the most
	report func(omitted, sources int, most map[string]int)

	mu      sync.Mutex
	omitted map[string]int // by source (as many as the Limiter tells apart)
	pending bool           // a report is scheduled
}

func newFailureLog(report func(int, int, map[string]int)) *failureLog {
	return &failureLog{bucket: ratelimit.New(failureLogRate, failureLogBurst), report: report, omitted: map[string]int{}}
}

// allow reports whether a line that stands for n failures of a source may be written. If not, they are counted as
// omitted.
func (f *failureLog) allow(source string, n int) bool {
	if f.bucket.Allow() {
		return true
	}
	if n == 0 {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.omitted[source] += n
	if !f.pending {
		f.pending = true
		time.AfterFunc(failureLogReport, func() { f.flush(nil) })
	}
	return false
}

// flush reports the omitted failures so far, and extra more (by source).
func (f *failureLog) flush(extra map[string]int) {
	f.mu.Lock()
	by := f.omitted
	f.omitted, f.pending = map[string]int{}, false
	f.mu.Unlock()
	total := 0
	for s, n := range extra {
		by[s] += n
	}
	for _, n := range by {
		total += n
	}
	if total == 0 {
		return
	}
	order := slices.SortedFunc(maps.Keys(by), func(a, b string) int {
		return cmp.Or(cmp.Compare(by[b], by[a]), cmp.Compare(a, b))
	})
	most := map[string]int{}
	for _, s := range order[:min(len(order), failureLogMost)] {
		most[s] = by[s]
	}
	f.report(total, len(by), most)
}
