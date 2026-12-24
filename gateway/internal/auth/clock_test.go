package auth

import (
	"testing"
	"time"
	"unsafe"
)

// suspended returns t after the machine was suspended for d: the wall clock moved, the monotonic clock did not.
func suspended(t *testing.T, at time.Time, d time.Duration) time.Time {
	t.Helper()
	out := at.Add(d)
	type layout struct { // of time.Time; ext is the monotonic reading when there is one
		wall uint64
		ext  int64
		loc  *time.Location
	}
	(*layout)(unsafe.Pointer(&out)).ext -= int64(d)
	if out.Sub(at) != 0 || out.Round(0).Sub(at.Round(0)) != d {
		t.Skip("time.Time has another layout in this version of Go")
	}
	return out
}

// Sessions, re-authentication and enrollment tokens also expire while the machine is suspended
func TestExpiryDuringSuspend(t *testing.T) {
	start := time.Now()
	now := start
	ss := NewSessions()
	ss.now = func() time.Time { return now }
	s, err := ss.New([]byte("c"), true)
	if err != nil {
		t.Fatal(err)
	}
	tk := NewTokens()
	tk.now = func() time.Time { return now }
	tok, _, err := tk.Issue(true, "")
	if err != nil {
		t.Fatal(err)
	}

	now = suspended(t, start, AdminReauthLimit+time.Second)
	if ss.AdminFresh(s) {
		t.Error("the re-authentication is still fresh")
	}
	if _, ok := tk.Lookup(tok); !ok {
		t.Error("the token expired early")
	}
	now = suspended(t, start, EnrollTokenTTL)
	if _, ok := tk.Lookup(tok); ok {
		t.Error("the token is still valid")
	}
	if _, ok := ss.Peek(s.ID); !ok {
		t.Error("the session expired early")
	}
	now = suspended(t, start, SessionIdle)
	if _, ok := ss.Peek(s.ID); ok {
		t.Error("the session is still valid")
	}
}

// Setting the wall clock back does not extend a limit
func TestExpiryWallClockSetBack(t *testing.T) {
	start := time.Now()
	later := suspended(t, start.Add(time.Hour), -2*time.Hour)
	if got := since(later, start); got != time.Hour {
		t.Errorf("since = %v", got)
	}
	if !passed(later, start.Add(time.Minute)) {
		t.Error("the deadline has not passed")
	}
}
