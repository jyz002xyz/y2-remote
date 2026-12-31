package rtc

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

const (
	stConnected    = webrtc.PeerConnectionStateConnected
	stDisconnected = webrtc.PeerConnectionStateDisconnected
)

func holdPeer(t *testing.T, sink Sink, supported bool) *Peer {
	p := testPeer(sink, InputRate)
	t.Cleanup(p.video.close)
	p.channels[LabelInput] = &webrtc.DataChannel{}
	p.resumeTimeout = resumeTimeout
	if supported {
		p.AllowInputHold()
	}
	return p
}

func is(s webrtc.PeerConnectionState) func() webrtc.PeerConnectionState {
	return func() webrtc.PeerConnectionState { return s }
}

func resumeMsg(seq, id int) string { return fmt.Sprintf(`{"seq":%d,"t":"resume","id":%d}`, seq, id) }

// What was sent before the answer is discarded, whatever it is, and what is sent after it passes
func TestInputHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recSink{}
		p := holdPeer(t, rec, true)
		input := func(data string) {
			t.Helper()
			if err := send(t, p, LabelInput, data); err != nil {
				t.Fatal(err)
			}
		}
		input(keyMsg(1, "ShiftLeft", true))
		input(`{"seq":2,"t":"button","x":0.5,"y":0.5,"b":1}`)
		p.followState(stDisconnected, is(stDisconnected))
		p.releaseAll("client not responding")

		// Old input arrives before the question, and between the question and its answer
		input(keyMsg(3, "KeyA", true))
		p.followState(stConnected, is(stConnected))
		input(keyMsg(4, "KeyA", false))
		input(`{"seq":5,"t":"button","x":0.5,"y":0.5,"b":0}`)
		input(`{"seq":6,"t":"wheel","x":0.5,"y":0.5,"dx":0,"dy":120}`)
		input(`{"seq":7,"t":"text","text":"old"}`)
		input(`{"seq":8,"t":"release_all"}`)
		if err := send(t, p, LabelMotion, `{"x":0.1,"y":0.1}`); err != nil {
			t.Fatal(err)
		}
		if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"ShiftLeft:down", "BUTTON", "release_all"}) {
			t.Fatalf("while held: %v", got)
		}
		if len(p.heldKeys) != 0 || p.buttons != 0 {
			t.Fatalf("still held down: %v %d", p.heldKeys, p.buttons)
		}

		input(resumeMsg(9, 1))
		input(keyMsg(10, "KeyB", true))
		if err := send(t, p, LabelMotion, `{"x":0.1,"y":0.1}`); err != nil {
			t.Fatal(err)
		}
		if got := codes(rec.sent()[3:]); !reflect.DeepEqual(got, []string{"KeyB:down", "MOTION"}) {
			t.Fatalf("after the answer: %v", got)
		}
		time.Sleep(2 * resumeTimeout)
		synctest.Wait()
		if p.closed {
			t.Fatal("closed although the answer came")
		}
		if n := p.Stats().SeqErrors; n != 0 {
			t.Fatalf("%d sequence errors", n)
		}
	})
}

// The terminal's channel is held like the input channel, with an answer of its own: what is typed before it is discarded,
// and messages about the terminal pass
func TestTerminalHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := holdPeer(t, &recSink{}, true)
		var ended atomic.Int32
		p.hooks.OnResumeTimeout = func() { ended.Add(1) }
		p.term = newTermChannel(nil)
		put := func(text bool, data string) {
			t.Helper()
			if err := p.handle(LabelTerminal, webrtc.DataChannelMessage{IsString: text, Data: []byte(data)}); err != nil {
				t.Fatal(err)
			}
		}
		want := func(want ...string) {
			t.Helper()
			var got []string
			for _, m := range p.term.queue {
				got = append(got, string(m.Data))
			}
			if p.term.queue = nil; !slices.Equal(got, want) {
				t.Fatalf("%q, want %q", got, want)
			}
		}
		resume := func(id int) string { return fmt.Sprintf(`{"type":"resume","id":%d}`, id) }
		put(false, "a")
		put(true, resume(0)) // nobody asked
		p.followState(stDisconnected, is(stDisconnected))
		put(false, "old")
		p.followState(stConnected, is(stConnected))
		put(false, "old")
		put(true, `{"type":"resize"}`)
		if err := send(t, p, LabelInput, resumeMsg(1, 1)); err != nil { // says nothing about the other channel
			t.Fatal(err)
		}
		put(false, "old")
		put(true, resume(7))
		put(false, "old")
		put(true, resume(1))
		put(false, "b")
		want("a", `{"type":"resize"}`, "b")

		// Without its answer the connection ends, although the input channel has one
		p.followState(stDisconnected, is(stDisconnected))
		p.followState(stConnected, is(stConnected))
		if err := send(t, p, LabelInput, resumeMsg(2, 2)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(resumeTimeout + time.Second)
		synctest.Wait()
		if n := ended.Load(); n != 1 {
			t.Fatalf("ended %d times", n)
		}

		// But not for a terminal that was closed meanwhile
		p.followState(stDisconnected, is(stDisconnected))
		p.followState(stConnected, is(stConnected))
		if err := send(t, p, LabelInput, resumeMsg(3, 3)); err != nil {
			t.Fatal(err)
		}
		p.closeTerminal()
		time.Sleep(resumeTimeout + time.Second)
		synctest.Wait()
		if n := ended.Load(); n != 1 {
			t.Fatalf("ended %d times", n)
		}
	})
}

// An answer whose sequence number does not follow is not used: something before it is missing
func TestInputHoldAnswerOutOfOrder(t *testing.T) {
	rec := &recSink{}
	p := holdPeer(t, rec, true)
	p.resumeTimeout = time.Hour
	if err := send(t, p, LabelInput, keyMsg(1, "KeyA", true)); err != nil {
		t.Fatal(err)
	}
	p.followState(stDisconnected, is(stDisconnected))
	p.followState(stConnected, is(stConnected))
	if err := send(t, p, LabelInput, resumeMsg(5, 1)); err == nil {
		t.Error("no error")
	}
	if !p.hold.held {
		t.Error("input passes again")
	}
}

// A page from an older version does not know the question: its input is never held
func TestInputHoldOldPage(t *testing.T) {
	rec := &recSink{}
	p := holdPeer(t, rec, false)
	p.followState(stDisconnected, is(stDisconnected))
	p.followState(stConnected, is(stConnected))
	if err := send(t, p, LabelInput, keyMsg(1, "KeyA", true)); err != nil || len(rec.sent()) != 1 {
		t.Fatalf("%v, %d passed", err, len(rec.sent()))
	}
	// An answer nobody asked for changes nothing
	if err := send(t, p, LabelInput, resumeMsg(2, 1)); err != nil {
		t.Fatal(err)
	}
}

// The answer to an earlier question does not count: input piled up again in the second interruption
func TestInputHoldStaleAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := &recSink{}
		p := holdPeer(t, rec, true)
		p.followState(stDisconnected, is(stDisconnected))
		p.followState(stConnected, is(stConnected)) // question 1
		p.followState(stDisconnected, is(stDisconnected))
		_ = send(t, p, LabelInput, resumeMsg(1, 1))
		_ = send(t, p, LabelInput, keyMsg(2, "KeyA", true))
		p.followState(stConnected, is(stConnected)) // question 2
		_ = send(t, p, LabelInput, resumeMsg(3, 1))
		_ = send(t, p, LabelInput, keyMsg(4, "KeyB", true))
		if n := len(rec.sent()); n != 0 {
			t.Fatalf("%d passed", n)
		}
		_ = send(t, p, LabelInput, resumeMsg(5, 2))
		_ = send(t, p, LabelInput, keyMsg(6, "KeyC", true))
		if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"KeyC:down"}) {
			t.Fatalf("%v", got)
		}
	})
}

// No answer: the connection is ended, once
func TestInputHoldNoAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := holdPeer(t, &recSink{}, true)
		var ended atomic.Int32
		p.hooks.OnResumeTimeout = func() { ended.Add(1) }
		p.followState(stDisconnected, is(stDisconnected))
		time.Sleep(10 * resumeTimeout) // still interrupted: WebRTC decides when to give up
		synctest.Wait()
		if ended.Load() != 0 {
			t.Fatal("ended while interrupted")
		}
		p.followState(stConnected, is(stConnected))
		p.followState(stConnected, is(stConnected))
		time.Sleep(resumeTimeout - time.Millisecond)
		synctest.Wait()
		if ended.Load() != 0 {
			t.Fatal("ended too early")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if n := ended.Load(); n != 1 {
			t.Fatalf("ended %d times", n)
		}
	})
}

// Whatever happens in whatever order, input does not stay held for longer than the timeout while the connection
// works, and nothing older than the last interruption passes
func TestInputHoldAnyOrder(t *testing.T) {
	for seed := range uint64(300) {
		synctest.Test(t, func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 1))
			rec := &recSink{}
			p := holdPeer(t, rec, true)
			var ended atomic.Bool
			p.hooks.OnResumeTimeout = func() { ended.Store(true) }
			real := stConnected
			now := func() webrtc.PeerConnectionState { return real }
			var late []webrtc.PeerConnectionState // notices not delivered yet, in any order
			seq := 0
			var worksSince time.Time
			for range 60 {
				switch r.IntN(6) {
				case 0:
					if real == stConnected {
						real = stDisconnected
					} else {
						real = stConnected
						worksSince = time.Now()
					}
					late = append(late, real)
				case 1, 2:
					if len(late) > 0 {
						i := r.IntN(len(late))
						s := late[i]
						late = slices.Delete(late, i, i+1)
						p.followState(s, now)
					}
				case 3: // the answer to the current question, or to an old one
					seq++
					_ = send(t, p, LabelInput, resumeMsg(seq, max(1, int(p.hold.id)-r.IntN(2))))
				case 4:
					held, before := p.hold.held, len(rec.sent())
					seq++
					_ = send(t, p, LabelInput, keyMsg(seq, "KeyA", r.IntN(2) == 0))
					if passed := len(rec.sent()) > before; passed == held {
						t.Fatalf("seed %d: held %v, passed %v", seed, held, passed)
					}
				case 5:
					time.Sleep(time.Duration(r.IntN(3000)) * time.Millisecond)
				}
				synctest.Wait()
				if ended.Load() {
					return
				}
				if p.hold.held && len(late) == 0 && real == stConnected && time.Since(worksSince) > resumeTimeout+3*time.Second && !p.hold.asked {
					t.Fatalf("seed %d: held without a question", seed)
				}
			}
			for _, s := range late {
				p.followState(s, now)
			}
			if real != stConnected {
				real = stConnected
				p.followState(real, now)
			}
			time.Sleep(resumeTimeout + time.Second)
			synctest.Wait()
			if p.hold.held && !ended.Load() {
				t.Fatalf("seed %d: input stays held", seed)
			}
		})
	}
}

func TestParseResume(t *testing.T) {
	m, meta, err := ParseClientMessage(LabelInput, []byte(resumeMsg(7, 3)))
	if m != nil || err != nil || meta.Seq != 7 || meta.Resume != 3 {
		t.Fatalf("%v %+v %v", m, meta, err)
	}
	for _, s := range []string{
		`{"seq":1,"t":"resume"}`, `{"seq":1,"t":"resume","id":0}`, `{"seq":1,"t":"resume","id":-1}`, `{"t":"resume","id":1}`,
		`{"seq":1,"t":"resume","id":1,"text":"x"}`, `{"seq":1,"t":"resume","id":1,"src":"keydown"}`, `{"seq":1,"t":"resume","id":1,"b":0}`,
		`{"seq":1,"t":"key","code":"KeyA","down":true,"id":1}`, `{"seq":1,"t":"release_all","id":1}`,
	} {
		if _, _, err := ParseClientMessage(LabelInput, []byte(s)); err == nil {
			t.Errorf("accepted %s", s)
		}
	}
}

// relay passes UDP between one client and the gateway, and can stop either direction.
type relay struct {
	front, back net.PacketConn // towards the client, towards the gateway
	client      atomic.Pointer[net.Addr]
	up, down    atomic.Bool // stopped: client -> gateway, gateway -> client
}

func newRelay(t *testing.T, gateway string) *relay {
	t.Helper()
	r := &relay{}
	for _, c := range []*net.PacketConn{&r.front, &r.back} {
		l, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		*c = l
	}
	gw, err := net.ResolveUDPAddr("udp4", gateway)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		b := make([]byte, 65536)
		for {
			n, from, err := r.front.ReadFrom(b)
			if err != nil {
				return
			}
			r.client.Store(&from)
			if !r.up.Load() {
				_, _ = r.back.WriteTo(b[:n], gw)
			}
		}
	}()
	go func() {
		b := make([]byte, 65536)
		for {
			n, _, err := r.back.ReadFrom(b)
			if err != nil {
				return
			}
			if to := r.client.Load(); to != nil && !r.down.Load() {
				_, _ = r.front.WriteTo(b[:n], *to)
			}
		}
	}()
	return r
}

// Real connections through a relay. Keys typed during the interruption are retransmitted by the input channel and
// arrive after it, and none of them reaches the helper
func TestInputHoldRealInterruption(t *testing.T) {
	for _, c := range []struct {
		name     string
		up, down bool
		answers  bool
		longer   time.Duration // the interruption goes on after the gateway noticed it
		sending  bool          // the gateway has a full packet to retransmit, as the statistics of some seconds are
	}{
		{"both directions", true, true, true, 0, false},
		{"only the gateway notices", true, false, true, 0, false},
		{"the page does not answer", true, true, false, 0, false},
		// The pauses between two retransmissions have grown by then
		{"for longer", true, true, true, 13 * time.Second, false},
		// Without sctpRTOMax, the gateway would retransmit after 1, 3, 7, 15 and then only 31 seconds, and the question
		// would wait for that: after a timeout, no more than one packet may be on its way
		{"while the gateway was sending", true, true, true, 11 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e, err := NewEngine(net.IPv4(127, 0, 0, 1), 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(e.Close)
			// The port of the UDP socket (the TCP one has its own when the port is 0)
			rl := newRelay(t, e.udp.LocalAddr().String())

			se := webrtc.SettingEngine{}
			se.SetIncludeLoopbackCandidate(true)
			se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
			se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
			se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
			if c.sending {
				se.SetSCTPRTOMax(time.Second) // only the gateway's pauses are to matter
			}
			m := &webrtc.MediaEngine{}
			if err := m.RegisterDefaultCodecs(); err != nil {
				t.Fatal(err)
			}
			client, err := webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { client.Close() })
			if _, err := client.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
				t.Fatal(err)
			}
			control, err := client.CreateDataChannel(LabelControl, nil)
			if err != nil {
				t.Fatal(err)
			}
			input, err := client.CreateDataChannel(LabelInput, nil)
			if err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			seq := 0
			type_ := func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				seq++
				if err := input.SendText(fmt.Sprintf(`{"seq":%d,`, seq) + fmt.Sprintf(format, args...) + "}"); err != nil {
					t.Error(err)
				}
			}
			key := func(code string) { type_(`"t":"key","code":%q,"down":true`, code) }
			answered, dropped := make(chan struct{}, 10), make(chan struct{}, 10)
			control.OnMessage(func(msg webrtc.DataChannelMessage) {
				var v struct {
					Type string
					ID   int
				}
				_ = json.Unmarshal(msg.Data, &v)
				switch {
				case v.Type == "input_hold" && c.answers:
					key("KeyO") // typed just before the answer: still old
					type_(`"t":"resume","id":%d`, v.ID)
					answered <- struct{}{}
				case v.Type == "input_dropped":
					dropped <- struct{}{}
				}
			})

			rec := &recSink{}
			states := make(chan webrtc.PeerConnectionState, 20)
			timedOut := make(chan struct{})
			var p *Peer
			p, err = e.NewPeer(rec, discardLogger(), Hooks{
				OnState: func(s webrtc.PeerConnectionState) {
					if s == stDisconnected {
						p.mu.Lock()
						if !p.hold.held { // otherwise old input could press keys again after the release
							t.Error("released before the input is held")
						}
						p.mu.Unlock()
						p.ReleaseAll("client not responding")
					}
					states <- s
				},
				OnResumeTimeout: func() { close(timedOut) },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(p.Close)
			p.AllowInputHold()
			offer, err := client.CreateOffer(nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.SetLocalDescription(offer); err != nil {
				t.Fatal(err)
			}
			gathered := webrtc.GatheringCompletePromise(p.pc)
			// The offer has no candidates, and the answer only the relay's: there is no other way between the two
			if _, err := p.HandleOffer(offer.SDP); err != nil {
				t.Fatal(err)
			}
			<-gathered
			var lines []string
			for l := range strings.SplitSeq(p.pc.LocalDescription().SDP, "\r\n") {
				if !strings.HasPrefix(l, "a=candidate:") {
					lines = append(lines, l)
				}
			}
			if err := client.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: strings.Join(lines, "\r\n")}); err != nil {
				t.Fatal(err)
			}
			zero := uint16(0)
			if err := client.AddICECandidate(webrtc.ICECandidateInit{SDPMLineIndex: &zero,
				Candidate: fmt.Sprintf("candidate:1 1 udp 2130706431 127.0.0.1 %d typ host", rl.front.LocalAddr().(*net.UDPAddr).Port)}); err != nil {
				t.Fatal(err)
			}
			wait := func(want webrtc.PeerConnectionState) {
				t.Helper()
				for deadline := time.After(40 * time.Second); ; {
					select {
					case s := <-states:
						if s == want {
							return
						}
					case <-deadline:
						t.Fatalf("the gateway did not get to %v", want)
					}
				}
			}
			arrived := func(code string) {
				t.Helper()
				for range 1500 {
					if slices.Contains(codes(rec.sent()), code) {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
				t.Fatalf("%s did not arrive: %v", code, codes(rec.sent()))
			}

			wait(stConnected)
			for input.ReadyState() != webrtc.DataChannelStateOpen {
				time.Sleep(10 * time.Millisecond)
			}
			key("ShiftLeft")
			arrived("ShiftLeft:down")

			rl.up.Store(c.up)
			rl.down.Store(c.down)
			if c.sending {
				p.SendControl(map[string]any{"type": "stats", "filler": strings.Repeat("x", 1150)})
			}
			key("KeyO")
			time.Sleep(time.Second)
			key("KeyO")
			wait(stDisconnected)
			key("KeyO")
			p.SendControl(map[string]any{"type": "stats"}) // the gateway has something to retransmit too
			time.Sleep(c.longer)
			rl.up.Store(false)
			rl.down.Store(false)
			wait(stConnected)
			back := time.Now()

			if !c.answers {
				select {
				case <-timedOut:
				case <-time.After(resumeTimeout + 10*time.Second):
					t.Fatal("input stays held")
				}
				if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"ShiftLeft:down", "release_all"}) {
					t.Fatalf("%v", got)
				}
				return
			}
			select {
			case <-answered:
				t.Logf("answered %v after the connection was back", time.Since(back).Round(time.Millisecond))
			case <-timedOut:
				t.Fatal("timed out")
			case <-time.After(resumeTimeout + 10*time.Second):
				t.Fatal("the gateway did not ask")
			}
			key("KeyN")
			arrived("KeyN:down")
			t.Logf("input passes %v after the connection was back", time.Since(back).Round(time.Millisecond))
			select {
			case <-dropped:
			case <-time.After(10 * time.Second):
				t.Error("the page was not told that input was dropped")
			}
			if got := codes(rec.sent()); !reflect.DeepEqual(got, []string{"ShiftLeft:down", "release_all", "KeyN:down"}) {
				t.Fatalf("%v", got)
			}
		})
	}
}
