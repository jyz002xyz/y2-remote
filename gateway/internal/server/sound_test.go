package server

import (
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Neither sound = false nor a helper that is trusted less lets a device hear anything
func TestSoundAllowed(t *testing.T) {
	for _, c := range []struct {
		cfg  Config
		want bool
	}{
		{Config{}, true},
		{Config{HelperTrust: HelperTrustNormal}, true},
		{Config{HelperTrust: HelperTrustLow}, false},
		{Config{NoSound: true}, false},
	} {
		s := &Server{cfg: c.cfg}
		if got := s.soundAllowed(); got != c.want {
			t.Errorf("%+v: %v", c.cfg, got)
		}
		if s.soundAvailable() {
			t.Errorf("%+v: available without a helper", c.cfg)
		}
		s.onHelperSound(&ipc.AudioFrame{Data: []byte{1}}) // no engine yet: does not panic
	}
}
