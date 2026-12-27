package server

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Screen sharing stopped on the host (CONTROL capture_closed) stays stopped until someone presses "Reconnect" on a
// client: only a connection with /ws?resume=1 starts it again (docs/IPC.md section 9.3). A restart of the helper or of
// the gateway, a page that connects again by itself and another device do not. The state is kept in a file next to the
// audit log, so that it outlives the gateway.

const stoppedFile = "sharing-stopped"

func (s *Server) stoppedPath() string {
	p := s.audit.Path()
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), stoppedFile)
}

// loadStopped takes over the state a previous gateway process left.
func (s *Server) loadStopped() {
	p := s.stoppedPath()
	if p == "" {
		return
	}
	switch _, err := os.Lstat(p); {
	case err == nil:
		s.log.Info("screen sharing was stopped on the host before the gateway started; it stays stopped until a client asks for it")
	case errors.Is(err, fs.ErrNotExist):
		return
	default: // cannot tell: the side that shows nothing
		s.log.Warn("cannot check whether screen sharing was stopped on the host; taking it as stopped", "path", p, "err", err)
	}
	s.mu.Lock()
	s.stopped = ipc.CaptureClosedExternal
	s.mu.Unlock()
}

// setStopped records that screen sharing was stopped on the host (reason of capture_closed), or that a client asked
// for it again (""). The caller then calls updateCapture.
func (s *Server) setStopped(reason string) (was string) {
	s.stoppedMu.Lock() // keeps the file in step with the state
	defer s.stoppedMu.Unlock()
	return s.setStoppedLocked(reason)
}

// setStoppedLocked is setStopped (call with stoppedMu held).
func (s *Server) setStoppedLocked(reason string) (was string) {
	s.mu.Lock()
	was = s.stopped
	s.stopped = reason
	s.stoppedTold = map[string]bool{}
	s.mu.Unlock()
	if s.stoppedPath() == "" || (was == "") == (reason == "") {
		return was
	}
	s.saveStoppedLocked(true)
	return was
}

// stoppedRetry is how long to wait before trying again to write the file (tests shorten it).
var stoppedRetry = 10 * time.Second

// saveStoppedLocked brings the file in step with the state (call with stoppedMu held). It keeps trying while that
// fails, for example while the disk is full.
func (s *Server) saveStoppedLocked(warn bool) {
	if s.stoppedTimer != nil {
		s.stoppedTimer.Stop()
		s.stoppedTimer = nil
	}
	p := s.stoppedPath()
	stopped := s.stoppedReason() != ""
	var err error
	if stopped {
		err = fsutil.WriteFileAtomic(p, nil)
	} else if err = os.Remove(p); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil {
		return
	}
	if warn {
		s.log.Warn("cannot save whether screen sharing is stopped; a restart of the gateway would not know it (trying again)", "path", p, "stopped", stopped, "err", err)
	}
	s.stoppedTimer = time.AfterFunc(stoppedRetry, func() {
		s.stoppedMu.Lock()
		defer s.stoppedMu.Unlock()
		s.saveStoppedLocked(false)
	})
}

// tellStopped tells a client that sharing was stopped on the host, and remembers which login session was told once send
// reports that the message arrived: a phone that went to sleep a moment ago still counts as connected.
func (s *Server) tellStopped(sid, reason string, send func(v any, arrived func())) {
	s.mu.Lock()
	if s.stoppedTold == nil {
		s.stoppedTold = map[string]bool{}
	}
	told := s.stoppedTold // setStopped starts a new map: arriving late does not count for the next time it is stopped
	s.mu.Unlock()
	send(captureClosedMsg(reason), func() {
		s.mu.Lock()
		told[sid] = true
		s.mu.Unlock()
	})
}

// After stopLimit stops on the host within stopWindow, "Reconnect" does not start sharing for stopWindow. The helpers have
// the same limit, but count from zero when they start again.
const (
	stopLimit  = 3
	stopWindow = 5 * time.Minute
)

// countStop counts a stop on the host and reports whether the limit was reached. With "repeated" the helper reached its
// own limit, or refuses to start because of it: nobody has to have stopped anything then, so it is not counted.
func (s *Server) countStop(now time.Time, reason string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if reason == ipc.CaptureClosedRepeated {
		s.stops, s.resumeAfter = nil, now.Add(stopWindow)
		return true
	}
	s.stops = slices.DeleteFunc(s.stops, func(t time.Time) bool { return now.Sub(t) >= stopWindow })
	s.stops = append(s.stops, now)
	if len(s.stops) < stopLimit {
		return false
	}
	s.stops, s.resumeAfter = nil, now.Add(stopWindow)
	return true
}

func (s *Server) stoppedReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// resume handles a connection made with "Reconnect". A device that was disconnected before sharing was stopped does
// not know about it: its "Reconnect" only connects, it is told, and pressing the button again starts sharing.
func (s *Server) resume(ss *session) {
	s.stoppedMu.Lock() // sharing that is stopped between the check and the change stays stopped
	s.mu.Lock()
	untold := s.stopped != "" && !s.stoppedTold[ss.sid]
	tooSoon := s.stopped != "" && time.Now().Before(s.resumeAfter)
	s.mu.Unlock()
	was := ""
	if !untold && !tooSoon {
		was = s.setStoppedLocked("")
	}
	s.stoppedMu.Unlock()
	if tooSoon {
		ss.log.Info("screen sharing was stopped on the host repeatedly; it stays stopped for a while")
		return
	}
	if untold {
		ss.log.Info("screen sharing was stopped on the host, which this client was not told yet; it stays stopped until the client asks again")
		return
	}
	if was != "" {
		ss.log.Info("a client asked for screen sharing again after it was stopped on the host")
		s.audit.Write("sharing_resumed", map[string]any{"session": audit.Ref(ss.sid), "conn": ss.conn, "remote": ss.remote})
		return
	}
	// The helper may have failed to start capturing (it reports nothing then), and when this connection replaces
	// another one the wanted state does not change: ask again if no picture has come. A helper that is capturing
	// ignores it
	s.mu.Lock()
	picture := s.plid != ""
	s.mu.Unlock()
	if !picture && s.link != nil {
		s.link.AskAgain()
	}
}

func captureClosedMsg(reason string) map[string]any {
	return map[string]any{"type": "capture_closed", "reason": reason}
}
