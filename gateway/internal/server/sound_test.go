package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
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

// soundRig is a gateway with a helper, both real enough for a device to listen.
type soundRig struct {
	*Server
	h     *testHelper
	url   string
	query string // of /ws
	audit string
	stop  chan struct{} // ends the sound that the helper sends
}

func newSoundRig(t *testing.T, cfg Config, caps ...string) *soundRig {
	t.Helper()
	r := &soundRig{Server: newTestServer(t, cfg), audit: filepath.Join(t.TempDir(), "audit.log")}
	a, err := audit.Open(r.audit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	r.Server.audit = a
	e, err := rtc.NewEngine(net.IPv4(127, 0, 0, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	r.engine.Store(e)
	r.h = withHelper(t, r.Server, caps)
	srv := httptest.NewServer(r.Handler())
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

// soundDevice is a device: a page with the switch for the sound.
type soundDevice struct {
	ws    *websocket.Conn
	pc    *webrtc.PeerConnection
	ctl   *webrtc.DataChannel
	heard chan byte // the first byte of each packet of sound
	mu    sync.Mutex
	sdp   string      // the answer
	told  chan string // the control messages (JSON)
}

func (r *soundRig) device(t *testing.T) *soundDevice {
	t.Helper()
	ck := login(t, r.Server)
	origin := r.plan.Origins[0]
	host := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	ws, _, err := websocket.Dial(t.Context(), strings.Replace(r.url, "http://", "ws://", 1)+"/ws"+r.query, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {origin}, "Cookie": {ck.String()}}, Host: host, Subprotocols: wsProtocols(ck)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(defaultMedia(t))).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	d := &soundDevice{ws: ws, pc: pc, heard: make(chan byte, 1000), told: make(chan string, 1000)}
	for _, k := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		if _, err := pc.AddTransceiverFromKind(k, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			t.Fatal(err)
		}
	}
	pc.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for tr.Kind() == webrtc.RTPCodecTypeAudio {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			if len(p.Payload) > 0 {
				d.heard <- p.Payload[0]
			}
		}
	})
	if d.ctl, err = pc.CreateDataChannel(rtc.LabelControl, nil); err != nil {
		t.Fatal(err)
	}
	open := make(chan struct{})
	d.ctl.OnOpen(func() { close(open) })
	d.ctl.OnMessage(func(m webrtc.DataChannelMessage) {
		select {
		case d.told <- string(m.Data):
		default:
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	if err := wsjson.Write(t.Context(), ws, signalMsg{Type: "offer", SDP: pc.LocalDescription().SDP}); err != nil {
		t.Fatal(err)
	}
	go func() {
		var early []webrtc.ICECandidateInit
		for {
			var m signalMsg
			if wsjson.Read(context.Background(), ws, &m) != nil {
				return
			}
			switch m.Type {
			case "answer":
				d.mu.Lock()
				d.sdp = m.SDP
				d.mu.Unlock()
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP}); err != nil {
					t.Error(err)
					return
				}
				for _, c := range early {
					_ = pc.AddICECandidate(c)
				}
			case "candidate":
				if pc.RemoteDescription() == nil {
					early = append(early, *m.Candidate)
				} else {
					_ = pc.AddICECandidate(*m.Candidate)
				}
			}
		}
	}()
	select {
	case <-open:
	case <-time.After(10 * time.Second):
		t.Fatal("the device did not connect")
	}
	return d
}

func defaultMedia(t *testing.T) *webrtc.MediaEngine {
	t.Helper()
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	return m
}

func (d *soundDevice) ask(t *testing.T, on bool) {
	t.Helper()
	if err := d.ctl.SendText(fmt.Sprintf(`{"type":"set_sound","active":%v}`, on)); err != nil {
		t.Fatal(err)
	}
}

// asked waits for the next set_sound that the helper gets.
func (r *soundRig) asked(t *testing.T, want bool) {
	t.Helper()
	if c := r.h.nextControl(t, ipc.CtrlSetSound, 5*time.Second); c == nil || *c.Active != want {
		t.Fatalf("set_sound %v, want %v", c, want)
	}
}

// notAsked checks that the helper gets no set_sound for a while.
func (r *soundRig) notAsked(t *testing.T) {
	t.Helper()
	if c := r.h.nextControl(t, ipc.CtrlSetSound, 200*time.Millisecond); c != nil {
		t.Fatalf("set_sound %v", *c.Active)
	}
}

// play sends sound marked with b for a while, and reports whether the device heard it.
func (r *soundRig) play(t *testing.T, d *soundDevice, b byte) bool {
	t.Helper()
	for i := range 25 {
		r.h.send(t, &ipc.AudioFrame{PTSMicros: uint64(i) * 20000, Data: []byte{b, 0xff}})
		for wait := time.After(20 * time.Millisecond); ; {
			select {
			case x := <-d.heard:
				if x == b {
					return true
				}
				continue
			case <-wait:
			}
			break
		}
	}
	return false
}

func (r *soundRig) audited(t *testing.T, event string) int {
	t.Helper()
	b, err := os.ReadFile(r.audit)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(b), `"`+event+`"`)
}

// A device hears the sound only between switching it on and off, and what the helper sends unasked is stopped
func TestSoundToDevice(t *testing.T) {
	r := newSoundRig(t, base(), ipc.CapSound)
	d := r.device(t)
	r.notAsked(t)
	if r.play(t, d, 1) {
		t.Fatal("heard without asking")
	}
	r.asked(t, false) // it was told to stop
	r.h.send(t, &ipc.Control{Kind: ipc.CtrlSoundState, Active: new(true)})
	time.Sleep(50 * time.Millisecond)
	if r.Info().Sound {
		t.Error("the status says that a device listens")
	}

	d.ask(t, true)
	r.asked(t, true)
	if !r.play(t, d, 2) {
		t.Fatal("not heard")
	}
	if !r.Info().Sound {
		t.Error("the status does not say that a device listens")
	}
	r.pushHelperState() // a new screen sharing period
	r.asked(t, true)
	r.pushHelperState()
	r.asked(t, true)

	r.setStopped(ipc.CaptureClosedExternal) // the stop button on the host
	if r.play(t, d, 3) {
		t.Error("heard after the stop on the host")
	}
	r.asked(t, false)
	r.setStopped("")
	r.pushHelperState()
	r.asked(t, true)

	d.ask(t, false)
	r.asked(t, false)
	if r.play(t, d, 4) {
		t.Error("heard after switching off")
	}
	if a, b := r.audited(t, "sound_started"), r.audited(t, "sound_stopped"); a != 1 || b != 1 {
		t.Errorf("audit log: %d, %d", a, b)
	}
}

// Whichever way the connection ends, the helper is told to stop, and an old connection cannot start it again
func TestSoundEndsWithConnection(t *testing.T) {
	r := newSoundRig(t, base(), ipc.CapSound)
	d := r.device(t)
	d.ask(t, true)
	r.asked(t, true)
	old := func() *session { r.mu.Lock(); defer r.mu.Unlock(); return r.cur }()
	_ = d.ws.CloseNow()
	r.asked(t, false)
	r.onSound(old, true) // its message arrives late
	r.notAsked(t)

	d = r.device(t)
	r.notAsked(t)
	d.ask(t, true)
	r.asked(t, true)
	d2 := r.device(t) // takes over
	r.asked(t, false)
	_ = d.ctl.SendText(`{"type":"set_sound","active":true}`)
	r.notAsked(t)
	d2.ask(t, true)
	r.asked(t, true)
	if p := r.curPeer(); p == nil {
		t.Fatal("no connection")
	} else {
		p.Halt() // such as a revoked passkey
	}
	r.asked(t, false)
	if a, b := r.audited(t, "sound_started"), r.audited(t, "sound_stopped"); a != b+1 || b != 3 { // +1: onSound above
		t.Errorf("audit log: %d, %d", a, b)
	}
}

// With also-listen, the sound reaches a device on either network
func TestSoundOnBothNetworks(t *testing.T) {
	needLoopbacks(t)
	r := newSoundRig(t, bothConfig(), ipc.CapSound)
	lan := r.engine.Load() // where the test's devices connect
	other, err := rtc.NewEngine(net.IPv4(127, 0, 0, 2), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	r.engine.Store(other)
	r.lanEngine.Store(lan)
	d := r.device(t)
	d.ask(t, true)
	r.asked(t, true)
	if !r.play(t, d, 1) {
		t.Error("not heard over the network")
	}
}

// Where sound is not allowed, there is no line for it, and nothing a page sends changes that
func TestSoundRefused(t *testing.T) {
	low, off := base(), base()
	low.HelperTrust, off.NoSound = HelperTrustLow, true
	for name, c := range map[string]struct {
		cfg  Config
		caps []string
	}{"helper-trust = low": {low, []string{ipc.CapSound}}, "sound = false": {off, []string{ipc.CapSound}}, "an old helper": {base(), nil}} {
		t.Run(name, func(t *testing.T) {
			r := newSoundRig(t, c.cfg, c.caps...)
			d := r.device(t)
			allowed := c.caps == nil
			if _, ok := r.sessionExtra(false)["sound"]; ok != allowed {
				t.Errorf("/api/session: %v", ok)
			}
			if r.helperStatusMsg()["sound"] != false {
				t.Error("offered to the page")
			}
			d.mu.Lock()
			line := strings.Contains(d.sdp, "y2-remote-sound")
			d.mu.Unlock()
			if line != allowed {
				t.Errorf("a line for sound: %v", line)
			}
			d.ask(t, true)
			r.notAsked(t)
			r.h.send(t, &ipc.Control{Kind: ipc.CtrlSoundState, Active: new(true)})
			if r.play(t, d, 1) {
				t.Error("heard")
			}
			if r.Info().Sound && !allowed {
				t.Error("the status says that a device listens")
			}
			r.Server.mu.Lock()
			if r.soundOn && !allowed {
				t.Error("what the helper says about the sound is passed on")
			}
			r.Server.mu.Unlock()
		})
	}
}
