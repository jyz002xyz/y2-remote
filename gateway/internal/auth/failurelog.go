package auth

import (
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
)

// failureLog decides which failures are written one by one, and counts the others.
type failureLog struct {
	bucket *ratelimit.Bucket
	report func(omitted int) // called failureLogReport after the first omitted line, and by flush

	mu      sync.Mutex
	omitted int
	pending bool // a report is scheduled
}

func newFailureLog(report func(int)) *failureLog {
	return &failureLog{bucket: ratelimit.New(failureLogRate, failureLogBurst), report: report}
}

// allow reports whether a line that stands for n failures may be written. If not, they are counted as omitted.
func (f *failureLog) allow(n int) bool {
	if f.bucket.Allow() {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.omitted += n
	if !f.pending {
		f.pending = true
		time.AfterFunc(failureLogReport, func() { f.flush(0) })
	}
	return false
}

// flush reports the omitted failures so far, and extra more.
func (f *failureLog) flush(extra int) {
	f.mu.Lock()
	n := f.omitted + extra
	f.omitted, f.pending = 0, false
	f.mu.Unlock()
	if n > 0 {
		f.report(n)
	}
}
