package server

import (
	"log/slog"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// The host's sound (docs/ARCHITECTURE.md "Sound"; gateway/internal/rtc/sound.go).

// soundStopEvery is how often a helper that sends sound nobody wants is told to stop.
const soundStopEvery = time.Second

// soundAllowed reports whether a device may ask for the sound of the host: not with sound = false, and not from a
// helper that is trusted less, which could play anything to the person listening.
func (s *Server) soundAllowed() bool { return !s.cfg.NoSound && !s.lowTrust() }

// soundAvailable reports whether the helper can send it, too.
func (s *Server) soundAvailable() bool { return s.soundAllowed() && s.helperHas(ipc.CapSound) }

// soundWanted reports whether the current device wants the sound and may have it.
func (s *Server) soundWanted() bool {
	if !s.soundAllowed() || s.stoppedReason() != "" {
		return false
	}
	p := s.curPeer()
	return p != nil && p.SoundWanted()
}

func (s *Server) onHelperSound(f *ipc.AudioFrame) {
	if !s.soundWanted() {
		s.stopSound()
		return
	}
	for _, e := range s.engines() {
		e.WriteSound(f)
	}
}

func soundStateMsg(on bool) map[string]any {
	return map[string]any{"type": "sound_state", "active": on}
}

// setSoundState remembers whether the host's sound is being sent, and tells the client.
func (s *Server) setSoundState(on bool) {
	if !s.soundAllowed() {
		return
	}
	s.mu.Lock()
	changed := s.soundOn != on
	s.soundOn = on
	s.mu.Unlock()
	if changed {
		s.logHelper(slog.LevelInfo, "sound of the host", "sending", on)
	}
	s.sendToClient(soundStateMsg(on))
}

// onSound records that the client asked for the sound, or that it no longer wants it, and tells the helper.
func (s *Server) onSound(ss *session, on bool) {
	name := "sound_stopped"
	if on {
		name = "sound_started"
	}
	s.audit.Write(name, map[string]any{"session": audit.Ref(ss.sid), "conn": ss.conn})
	s.askSound(false)
}

// askSound tells the helper whether to record: whenever that may have changed, and with again in a new screen sharing
// period, which starts without sound. What is wanted is looked at and sent under one lock, so that the last message
// always says how things are, whichever connection caused it.
func (s *Server) askSound(again bool) {
	s.soundMu.Lock()
	defer s.soundMu.Unlock()
	if again {
		s.soundAsked = false
	}
	if want := s.soundWanted() && s.soundAvailable(); want != s.soundAsked {
		s.sendSetSound(want)
	}
}

// stopSound tells a helper to stop that sends sound although nobody wants it.
func (s *Server) stopSound() {
	s.soundMu.Lock()
	defer s.soundMu.Unlock()
	if now := time.Now(); !s.soundWanted() && now.Sub(s.soundStopped) >= soundStopEvery {
		s.soundStopped = now
		s.sendSetSound(false)
	}
}

// sendSetSound sends set_sound (call with soundMu held).
func (s *Server) sendSetSound(on bool) {
	if s.link == nil { // test servers without a helper connection
		return
	}
	if err := s.link.Send(&ipc.Control{Kind: ipc.CtrlSetSound, Active: &on}); err != nil {
		s.log.Debug("cannot send set_sound", "err", err)
		return
	}
	s.soundAsked = on
}
