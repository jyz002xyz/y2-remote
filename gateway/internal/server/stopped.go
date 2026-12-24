package server

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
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
	s.mu.Lock()
	was = s.stopped
	s.stopped = reason
	s.mu.Unlock()
	p := s.stoppedPath()
	if p == "" || (was == "") == (reason == "") {
		return was
	}
	var err error
	if reason != "" {
		err = os.WriteFile(p, nil, 0o600)
	} else if err = os.Remove(p); errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err != nil {
		s.log.Warn("cannot save whether screen sharing is stopped; a restart of the gateway would not know it", "path", p, "stopped", reason != "", "err", err)
	}
	return was
}

func (s *Server) stoppedReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}

// resume handles a connection made with "Reconnect".
func (s *Server) resume(ss *session) {
	if was := s.setStopped(""); was != "" {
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
		s.link.CaptureClosed()
	}
}

func captureClosedMsg(reason string) map[string]any {
	return map[string]any{"type": "capture_closed", "reason": reason}
}
