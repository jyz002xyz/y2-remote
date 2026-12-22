package rtc

import (
	"errors"
	"net"
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestCandidateLimit(t *testing.T) {
	e, err := NewEngine(net.IPv4(127, 0, 0, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	p, err := e.NewPeer(nopSink{}, discardLogger(), Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	c := webrtc.ICECandidateInit{Candidate: "candidate:1 1 udp 1 127.0.0.1 9 typ host"}
	for i := range MaxCandidates {
		if err := p.AddCandidate(c); errors.Is(err, ErrTooManyCandidates) {
			t.Fatalf("refused at %d", i)
		}
	}
	if err := p.AddCandidate(c); !errors.Is(err, ErrTooManyCandidates) {
		t.Fatalf("over the limit: %v", err)
	}
}
