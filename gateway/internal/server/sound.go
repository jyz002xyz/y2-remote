package server

import (
	"log/slog"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// The host's sound (docs/ARCHITECTURE.md "Sound"; gateway/internal/rtc/sound.go).

// soundAllowed reports whether a device may ask for the sound of the host: not with sound = false, and not from a
// helper that is trusted less, which could play anything to the person listening.
func (s *Server) soundAllowed() bool { return !s.cfg.NoSound && !s.lowTrust() }

// soundAvailable reports whether the helper can send it, too.
func (s *Server) soundAvailable() bool { return s.soundAllowed() && s.helperHas(ipc.CapSound) }

func (s *Server) onHelperSound(f *ipc.AudioFrame) {
	if !s.soundAllowed() || s.stoppedReason() != "" {
		return
	}
	if e := s.engine.Load(); e != nil {
		e.WriteSound(f)
	}
}

func soundStateMsg(on bool) map[string]any {
	return map[string]any{"type": "sound_state", "active": on}
}

// setSoundState remembers whether the host's sound is being sent, and tells the client.
func (s *Server) setSoundState(on bool) {
	s.mu.Lock()
	changed := s.soundOn != on
	s.soundOn = on
	s.mu.Unlock()
	if changed {
		s.logHelper(slog.LevelInfo, "sound of the host", "sending", on)
	}
	s.sendToClient(soundStateMsg(on))
}

// onSound records that the client asked for the sound, or that it no longer wants it. The peer tells the helper.
func (s *Server) onSound(ss *session, on bool) {
	name := "sound_stopped"
	if on {
		name = "sound_started"
	}
	s.audit.Write(name, map[string]any{"session": audit.Ref(ss.sid), "conn": ss.conn})
}

// resendSound asks for the sound again in a new screen sharing period, which starts without it.
func (s *Server) resendSound() {
	if p := s.curPeer(); p != nil && p.SoundWanted() && s.soundAvailable() {
		_ = s.link.Send(&ipc.Control{Kind: ipc.CtrlSetSound, Active: new(true)})
	}
}
