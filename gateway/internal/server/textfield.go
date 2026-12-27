package server

import "github.com/jyz002xyz/y2-remote/ipc"

// The focus of the host's text fields (capability text_field): a page whose own keyboard comes and goes by itself asks
// for it. The helper is asked only while a page wants it, so nothing is reported otherwise.

// fieldAvailable reports whether the page may ask. Not from a helper that is trusted less: it could open and close the
// keyboard under the fingers of the person typing.
func (s *Server) fieldAvailable() bool { return !s.lowTrust() && s.helperHas(ipc.CapTextField) }

func (s *Server) fieldWanted() bool {
	if !s.fieldAvailable() || s.stoppedReason() != "" {
		return false
	}
	p := s.curPeer()
	return p != nil && p.WatchesField()
}

// askField tells the helper whether to report the focus: when that has changed, and with again in a new screen sharing
// period, which starts without (as askSound).
func (s *Server) askField(again bool) {
	s.fieldMu.Lock()
	defer s.fieldMu.Unlock()
	if again {
		s.fieldAsked = false
	}
	want := s.fieldWanted()
	if want == s.fieldAsked || s.link == nil {
		return
	}
	if err := s.link.Send(&ipc.Control{Kind: ipc.CtrlWatchField, Active: &want}); err != nil {
		s.log.Debug("cannot send watch_field", "err", err)
		return
	}
	s.fieldAsked = want
}

// onTextField passes on what the helper reports, if the page asked for it. Not logged.
func (s *Server) onTextField(on bool) {
	if s.fieldWanted() {
		s.sendToClient(map[string]any{"type": "text_field", "active": on})
	}
}
