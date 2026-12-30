package rtc

import (
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/ipc"
)

type recRTP struct{ ch chan *rtp.Packet }

func (r recRTP) WriteRTP(p *rtp.Packet) error { r.ch <- p; return nil }

func (r recRTP) next(t *testing.T) *rtp.Packet {
	t.Helper()
	select {
	case p := <-r.ch:
		return p
	case <-time.After(5 * time.Second):
		t.Fatal("no packet")
		return nil
	}
}

func (r recRTP) none(t *testing.T) {
	t.Helper()
	select {
	case p := <-r.ch:
		t.Fatalf("unexpected packet %v", p)
	case <-time.After(50 * time.Millisecond):
	}
}

func audio(i int) *ipc.AudioFrame {
	return &ipc.AudioFrame{PTSMicros: uint64(i) * 20000, Data: []byte{byte(i)}}
}

type soundRig struct {
	*soundTrack
	out     recRTP
	dropped atomic.Uint64
	mu      sync.Mutex
	clock   time.Time
	slow    chan bool
}

func newSoundRig(t *testing.T) *soundRig {
	r := &soundRig{out: recRTP{make(chan *rtp.Packet, 100)}, clock: time.Now(), slow: make(chan bool, 10)}
	r.soundTrack = newSoundTrack(r.out, r.dropped.Load, func(s bool) { r.slow <- s })
	r.soundTrack.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.clock }
	t.Cleanup(r.close)
	return r
}

func (r *soundRig) advance(d time.Duration) { r.mu.Lock(); r.clock = r.clock.Add(d); r.mu.Unlock() }

func (r *soundRig) wantSlow(t *testing.T, want bool) {
	t.Helper()
	select {
	case got := <-r.slow:
		if got != want {
			t.Fatalf("slow %v, want %v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the page was not told")
	}
}

// Nothing is sent unless the page wants it, and the RTP clock follows the time of the helper
func TestSoundOnlyWhenWanted(t *testing.T) {
	r := newSoundRig(t)
	r.enqueue(audio(1))
	r.out.none(t)
	if !r.set(true) || r.set(true) {
		t.Error("set(true) should change something once")
	}
	r.enqueue(audio(2))
	a := r.out.next(t)
	r.enqueue(audio(5)) // two are missing
	b := r.out.next(t)
	if !a.Marker || b.Marker || b.SequenceNumber != a.SequenceNumber+1 || b.Timestamp-a.Timestamp != 3*960 {
		t.Errorf("headers %+v, %+v", a.Header, b.Header)
	}
	if !r.set(false) {
		t.Error("set(false) should change something")
	}
	r.enqueue(audio(6))
	r.out.none(t)
	r.close()
	if r.set(true) {
		t.Error("switched on after the end")
	}
	r.enqueue(audio(7)) // does not panic
}

// The writer is stuck: the oldest packets are dropped, and the helper's reader is never blocked
func TestSoundDropsOldest(t *testing.T) {
	out := recRTP{make(chan *rtp.Packet)}
	s := newSoundTrack(out, func() uint64 { return 0 }, func(bool) {})
	defer s.close()
	s.set(true)
	const n = 100
	for i := 1; i <= n; i++ {
		s.enqueue(audio(i))
	}
	var last byte
	got := 0
	for last != n {
		last = out.next(t).Payload[0]
		got++
	}
	if got > soundQueueLen+1 {
		t.Errorf("%d packets were kept, want %d at most", got, soundQueueLen+1)
	}
}

// Video comes first: sound pauses when video had to be dropped or packets are lost, and goes on later
func TestSoundPausesOnSlowConnection(t *testing.T) {
	r := newSoundRig(t)
	r.dropped.Store(7) // before the sound: does not count
	r.set(true)
	r.enqueue(audio(1))
	r.out.next(t)

	r.dropped.Add(1)
	r.enqueue(audio(2))
	r.wantSlow(t, true)
	r.advance(soundPause - time.Millisecond)
	r.enqueue(audio(3))
	r.out.none(t)
	r.advance(time.Millisecond)
	r.enqueue(audio(4))
	r.wantSlow(t, false)
	if p := r.out.next(t); !p.Marker || p.Payload[0] != 4 {
		t.Errorf("after the pause: %v", p)
	}

	r.report(soundLossLimit)
	r.report(soundLossLimit - 1)
	r.report(soundLossLimit)
	r.enqueue(audio(5))
	r.out.next(t) // not two in a row
	r.report(soundLossLimit)
	r.wantSlow(t, true)
	r.enqueue(audio(6))
	r.out.none(t)
}

// The gateway hears whether a page wants the sound, also when the connection ends without a word
func TestSetSoundIsReported(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, InputRate)
	if err := send(t, p, LabelControl, `{"type":"set_sound","active":true}`); err != nil || len(sink.sent()) != 0 {
		t.Fatalf("without an audio line: %v, %v", err, sink.sent())
	}
	var hooks []bool
	p.hooks.OnSound = func(on bool) { hooks = append(hooks, on) }
	p.sound = newSoundTrack(recRTP{make(chan *rtp.Packet, 10)}, p.video.Dropped, func(bool) {})
	for _, m := range []string{`true`, `true`, `false`, `true`} {
		if err := send(t, p, LabelControl, `{"type":"set_sound","active":`+m+`}`); err != nil {
			t.Fatal(err)
		}
	}
	if !p.SoundWanted() {
		t.Error("not wanted")
	}
	p.endSound()
	p.endSound()
	want := []bool{true, false, true, false}
	if !equal(hooks, want) || len(sink.sent()) != 0 {
		t.Errorf("hooks %v, want %v; sent %v", hooks, want, sink.sent())
	}
	for _, m := range []string{`{"type":"set_sound"}`, `{"type":"set_sound","active":true,"width":1}`, `{"type":"set_sound","active":true,"mode":"x"}`} {
		if err := send(t, p, LabelControl, m); err == nil {
			t.Errorf("accepted: %s", m)
		}
	}
}

func equal(a, b []bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// The answer has an audio line that sends only if the page offered one and the gateway allows sound
func TestSoundInAnswer(t *testing.T) {
	for _, c := range []struct{ offered, allowed, want bool }{{true, true, true}, {true, false, false}, {false, true, false}} {
		e, err := NewEngine(net.IPv4(127, 0, 0, 1), 0)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		client, err := webrtc.NewPeerConnection(webrtc.Configuration{})
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		kinds := []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo}
		if c.offered {
			kinds = append(kinds, webrtc.RTPCodecTypeAudio)
		}
		for _, k := range kinds {
			if _, err := client.AddTransceiverFromKind(k, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := client.CreateDataChannel(LabelControl, nil); err != nil {
			t.Fatal(err)
		}
		offer, err := client.CreateOffer(nil)
		if err != nil {
			t.Fatal(err)
		}
		p, err := e.NewPeer(nopSink{}, discardLogger(), Hooks{})
		if err != nil {
			t.Fatal(err)
		}
		defer p.Close()
		if c.allowed {
			p.AllowSound()
		}
		answer, err := p.HandleOffer(offer.SDP)
		if err != nil {
			t.Fatal(err)
		}
		_, line, _ := strings.Cut(answer, "\nm=audio ")
		if got := strings.Contains(line, "a=msid:y2-remote-sound sound") && strings.Contains(line, "opus/48000/2"); got != c.want {
			t.Errorf("%+v: sound in the answer %v:\n%s", c, got, answer)
		}
		if (p.soundTrack() != nil) != c.want {
			t.Errorf("%+v: track %v", c, p.soundTrack())
		} else if c.want && !strings.Contains(line, fmt.Sprintf("a=ssrc:%d ", p.soundTrack().ssrc)) {
			t.Errorf("the browser gets another number than %d:\n%s", p.soundTrack().ssrc, line)
		}
	}
}

// The loss of the video, in the same report, does not pause the sound
func TestLossOf(t *testing.T) {
	rr := &rtcp.ReceiverReport{Reports: []rtcp.ReceptionReport{{SSRC: 1, FractionLost: 200}, {SSRC: 2, FractionLost: 3}}}
	if got := lossOf(rr, 2); len(got) != 1 || got[0] != 3 {
		t.Errorf("%v", got)
	}
	if got := lossOf(rr, 7); len(got) != 0 {
		t.Errorf("%v", got)
	}
}
