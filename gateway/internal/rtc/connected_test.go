package rtc

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

// connect connects a client with a control channel to a new peer on 127.0.0.1, over ICE-TCP if tcp is true.
func connect(t *testing.T, tcp bool) (e *Engine, p *Peer, received <-chan string) {
	t.Helper()
	e, err := NewEngine(net.IPv4(127, 0, 0, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.Close() })

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	if tcp {
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeTCP4})
	} else {
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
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
	dc, err := client.CreateDataChannel(LabelControl, nil)
	if err != nil {
		t.Fatal(err)
	}
	msgs := make(chan string, 100)
	dc.OnMessage(func(m webrtc.DataChannelMessage) { msgs <- string(m.Data) })
	gathered := webrtc.GatheringCompletePromise(client)
	offer, err := client.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered

	open := make(chan struct{})
	p, err = e.NewPeer(nopSink{}, discardLogger(), Hooks{OnControlOpen: func() { close(open) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	p.SendControlArrived("x", func() { t.Error("a message sent before the channel was open has arrived") })
	answered := webrtc.GatheringCompletePromise(p.pc)
	if _, err := p.HandleOffer(client.LocalDescription().SDP); err != nil {
		t.Fatal(err)
	}
	<-answered
	if err := client.SetRemoteDescription(*p.pc.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-open:
	case <-time.After(15 * time.Second):
		t.Fatal("the control channel did not open")
	}
	return e, p, msgs
}

// The gateway learns when a message has reached the client's device
func TestSendControlArrived(t *testing.T) {
	_, p, received := connect(t, false)
	for _, s := range []string{"one", "two"} {
		arrived := make(chan struct{})
		p.SendControl("before")
		p.SendControlArrived(s, func() { close(arrived) }) // closing twice would panic
		p.SendControl("after")
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no word of its arrival", s)
		}
		for got := ""; !strings.Contains(got, s); {
			select {
			case got = <-received:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s was not received", s)
			}
		}
	}
}

// The ICE-TCP connection that carries a session is not closed to make room for others
func TestICETCPInUse(t *testing.T) {
	e, _, _ := connect(t, true)
	inUse := func() (n int) {
		e.tcpLimit.mu.Lock()
		defer e.tcpLimit.mu.Unlock()
		for c := range e.tcpLimit.conns {
			if c.inUse {
				n++
			}
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); inUse() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the connection of the session is not marked as in use")
		}
	}
}
