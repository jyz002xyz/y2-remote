package rtc

import (
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// The host's sound (docs/ARCHITECTURE.md "Sound"). The page offers an audio line only when /api/session says that sound
// is possible; nothing is sent on it until the page asks with set_sound, and the helper records nothing before that.
//
// Input and video come first. Sound has a short queue of its own that drops the oldest, and it pauses for a while when
// the connection cannot carry everything (video had to be dropped, or packets are lost).

const (
	soundQueueLen  = 10               // 200 ms
	soundRate      = 48000            // RTP clock of Opus
	soundPause     = 10 * time.Second // how long sound pauses on a connection that is too slow
	soundLossLimit = 26               // of 256: 10 % lost, in two reports in a row
)

func opusCap() webrtc.RTPCodecCapability {
	return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: soundRate, Channels: 2,
		SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1"}
}

// rtpWriter is where sound goes (webrtc.TrackLocalStaticRTP; replaced in tests).
type rtpWriter interface {
	WriteRTP(p *rtp.Packet) error
}

// soundTrack sends sound to one client while the client wants it.
type soundTrack struct {
	w       rtpWriter
	dropped func() uint64 // video frames dropped so far on this connection
	slow    func(bool)    // the connection became too slow for sound, or sound goes on
	now     func() time.Time
	ssrc    uint32 // its number in the reports of the browser

	mu      sync.Mutex
	q       chan *ipc.AudioFrame
	closed  bool
	on      bool
	until   time.Time // paused until then (zero: not paused)
	video   uint64    // dropped() when it was last looked at
	lossy   int       // reports of high loss in a row
	base    uint32    // RTP timestamp of PTS 0
	seq     uint16
	restart bool // the next packet starts a talkspurt
}

func newSoundTrack(w rtpWriter, dropped func() uint64, slow func(bool)) *soundTrack {
	t := &soundTrack{w: w, dropped: dropped, slow: slow, now: time.Now, q: make(chan *ipc.AudioFrame, soundQueueLen),
		base: rand.Uint32(), seq: uint16(rand.Uint32())}
	go t.run()
	return t
}

func (t *soundTrack) run() {
	for f := range t.q {
		t.mu.Lock()
		on, marker := t.on, t.restart
		t.restart = false
		if on {
			t.seq++
		}
		h := rtp.Header{Version: 2, Marker: marker, SequenceNumber: t.seq,
			Timestamp: t.base + uint32(f.PTSMicros/1000*(soundRate/1000)+f.PTSMicros%1000*(soundRate/1000)/1000)}
		t.mu.Unlock()
		if on {
			_ = t.w.WriteRTP(&rtp.Packet{Header: h, Payload: f.Data})
		}
	}
}

// set switches sound on or off and reports whether that changed anything.
func (t *soundTrack) set(on bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.on == on {
		return false
	}
	t.on, t.restart, t.until, t.lossy, t.video = on, on, time.Time{}, 0, t.dropped()
	return true
}

// enqueue puts one packet in the queue. It never blocks.
func (t *soundTrack) enqueue(f *ipc.AudioFrame) {
	t.mu.Lock()
	if t.closed || !t.on {
		t.mu.Unlock()
		return
	}
	now := t.now()
	if n := t.dropped(); n != t.video {
		t.video = n
		t.pauseLocked(now)
	}
	if !t.until.IsZero() {
		if now.Before(t.until) {
			t.mu.Unlock()
			return
		}
		t.until, t.restart = time.Time{}, true
		go t.slow(false)
	}
	for {
		select {
		case t.q <- f:
			t.mu.Unlock()
			return
		default:
		}
		select {
		case <-t.q:
		default:
		}
	}
}

// pauseLocked pauses sound because the connection is too slow (call with mu held).
func (t *soundTrack) pauseLocked(now time.Time) {
	if t.until.IsZero() {
		go t.slow(true)
	}
	t.until = now.Add(soundPause)
}

// report looks at the loss that the client reported for the sound.
func (t *soundTrack) report(lost uint8) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || !t.on || !t.until.IsZero() {
		return
	}
	if lost < soundLossLimit {
		t.lossy = 0
		return
	}
	if t.lossy++; t.lossy >= 2 {
		t.lossy = 0
		t.pauseLocked(t.now())
	}
}

func (t *soundTrack) close() {
	t.mu.Lock()
	if !t.closed {
		t.closed, t.on = true, false
		close(t.q)
	}
	t.mu.Unlock()
}

// AllowSound lets the page ask for the host's sound. Call it before HandleOffer.
func (p *Peer) AllowSound() { p.allowSound = true }

// addSound adds the sound track if the offer has an audio line for it.
func (p *Peer) addSound(offer string) error {
	if !p.allowSound || !strings.Contains(offer, "\nm=audio ") {
		return nil
	}
	// A media stream of its own: in the video's stream, a browser would delay the video to match the sound
	track, err := webrtc.NewTrackLocalStaticRTP(opusCap(), "sound", "y2-remote-sound")
	if err != nil {
		return err
	}
	sender, err := p.pc.AddTrack(track)
	if err != nil {
		return err
	}
	t := newSoundTrack(track, p.video.Dropped, func(slow bool) {
		p.log.Info("sound paused or resumed because of the speed of the connection", "paused", slow)
		p.SendControl(map[string]any{"type": "sound_slow", "slow": slow})
	})
	if enc := sender.GetParameters().Encodings; len(enc) > 0 {
		t.ssrc = uint32(enc[0].SSRC)
	}
	p.mu.Lock()
	p.sound = t
	p.mu.Unlock()
	go func() {
		for {
			pkts, _, err := sender.ReadRTCP()
			if err != nil {
				return
			}
			for _, pkt := range pkts {
				if rr, ok := pkt.(*rtcp.ReceiverReport); ok {
					for _, lost := range lossOf(rr, t.ssrc) {
						t.report(lost)
					}
				}
			}
		}
	}()
	return nil
}

// lossOf returns the loss that the report tells about the stream ssrc: a browser may put the video's into the same one.
func lossOf(rr *rtcp.ReceiverReport, ssrc uint32) (lost []uint8) {
	for _, r := range rr.Reports {
		if r.SSRC == ssrc {
			lost = append(lost, r.FractionLost)
		}
	}
	return lost
}

func (p *Peer) soundTrack() *soundTrack {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sound
}

// SoundWanted reports whether the page wants the host's sound now.
func (p *Peer) SoundWanted() bool {
	t := p.soundTrack()
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.on
}

// setSound handles set_sound from the page. The gateway asks the helper (hooks.OnSound): it knows whether another
// connection has taken over.
func (p *Peer) setSound(on bool) {
	if t := p.soundTrack(); t != nil && t.set(on) && p.hooks.OnSound != nil {
		p.hooks.OnSound(on)
	}
}

// endSound stops the sound when the connection ends, whether or not the page said so.
func (p *Peer) endSound() {
	t := p.soundTrack()
	if t == nil {
		return
	}
	on := t.set(false)
	t.close()
	if on && p.hooks.OnSound != nil {
		p.hooks.OnSound(false)
	}
}

// WriteSound passes a packet of the host's sound to each peer that wants it.
func (e *Engine) WriteSound(f *ipc.AudioFrame) {
	e.mu.Lock()
	peers := make([]*Peer, 0, len(e.peers))
	for p := range e.peers {
		peers = append(peers, p)
	}
	e.mu.Unlock()
	for _, p := range peers {
		if t := p.soundTrack(); t != nil {
			t.enqueue(f)
		}
	}
}
