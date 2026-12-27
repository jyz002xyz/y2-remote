// Package rtc handles the Pion WebRTC configuration, the per-peer video track and send queue, and the DataChannel.
package rtc

import (
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// h264Cap is the H.264 codec for the given profile-level-id.
func h264Cap(profileLevelID string) webrtc.RTPCodecCapability {
	return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264Fmtp(profileLevelID)}
}

// sctpRTOMax limits the pause between two retransmissions on the data channels, which doubles each time while the
// connection is interrupted (by default up to 60 s). After it, nothing new goes out before the next retransmission if a
// packet's worth is waiting, not even the question of hold.go, whose answer is due within resumeTimeout. The browser may
// pause too before it retransmits the answer.
const sctpRTOMax = time.Second

// Engine holds the WebRTC API settings and ICE sockets shared by all peers. Each peer has its own video track
// and send queue.
type Engine struct {
	se   webrtc.SettingEngine // the ICE sockets (mux) are shared by all peers
	addr string

	udp net.PacketConn
	tcp net.Listener

	tcpLimit *tcpLimit

	mu    sync.Mutex
	peers map[*Peer]struct{}

	// touched only from WriteFrame (single goroutine)
	lastPTS uint64
	havePTS bool
}

// NewEngine creates a WebRTC API whose ICE is restricted to UDP and TCP on ip:port.
// Host candidates are only for ip (loopback candidates are included when ip is loopback). No mDNS candidates
// are generated. The caller must validate ip (loopback or the Tailscale address range).
func NewEngine(ip net.IP, port int) (*Engine, error) {
	return newEngine(ip, port, netutil.Listen, netutil.ListenPacket)
}

// NewEngineBound is NewEngine with the sockets restricted by b (an address in an allowed network).
func NewEngineBound(ip net.IP, port int, b netutil.Binding) (*Engine, error) {
	return newEngine(ip, port,
		func(network, addr string) (net.Listener, error) { return netutil.ListenBound(network, addr, b) },
		func(network, addr string) (net.PacketConn, error) { return netutil.ListenPacketBound(network, addr, b) })
}

func newEngine(ip net.IP, port int, listen func(network, addr string) (net.Listener, error),
	listenPacket func(network, addr string) (net.PacketConn, error)) (*Engine, error) {
	if ip == nil {
		return nil, fmt.Errorf("no ICE IP specified")
	}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	udpNet, tcpNet := "udp4", "tcp4"
	types := []webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4}
	if ip.To4() == nil {
		udpNet, tcpNet = "udp6", "tcp6"
		types = []webrtc.NetworkType{webrtc.NetworkTypeUDP6, webrtc.NetworkTypeTCP6}
	}
	// exclusive on Windows (SO_EXCLUSIVEADDRUSE), like the HTTP listeners
	udp, err := listenPacket(udpNet, addr)
	if err != nil {
		return nil, fmt.Errorf("cannot open ICE UDP: %w", err)
	}
	tcp, err := listen(tcpNet, addr)
	if err != nil {
		udp.Close()
		return nil, fmt.Errorf("cannot open ICE TCP: %w", err)
	}

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(ip.IsLoopback())
	se.SetIPFilter(func(c net.IP) bool { return c.Equal(ip) })
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes(types)
	se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udp))
	limit := newTCPLimit(tcp, maxICETCP, maxICETCPPerIP)
	se.SetICETCPMux(ice.NewTCPMuxDefault(ice.TCPMuxParams{
		Listener:                     limit,
		ReadBufferSize:               64,
		WriteBufferSize:              4 << 20, // as webrtc.NewICETCPMux
		FirstStunBindTimeout:         iceTCPFirstSTUN,
		AliveDurationForConnFromStun: iceTCPUnclaimed,
	}))
	// Browsers are always the side that opens ICE-TCP connections; the gateway opens none
	se.DisableActiveTCP(true)
	se.SetSCTPRTOMax(sctpRTOMax)

	e := &Engine{
		se:       se,
		addr:     addr,
		udp:      udp,
		tcp:      tcp,
		tcpLimit: limit,
		peers:    map[*Peer]struct{}{},
	}
	if _, err := e.newAPI(DefaultProfileLevelID); err != nil {
		udp.Close()
		tcp.Close()
		return nil, err
	}
	return e, nil
}

// newAPI creates a WebRTC API that has only H.264 with the given profile-level-id. The profile-level-id is
// determined by the SPS of the actual stream and may differ per peer, so the API (MediaEngine) is created per
// peer (the ICE sockets are shared).
func (e *Engine) newAPI(profileLevelID string) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}}
	c := h264Cap(profileLevelID)
	c.RTCPFeedback = fb
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: c, PayloadType: 102}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: opusCap(), PayloadType: 111}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	// playout-delay: negotiated only when the client puts it in the offer (rtc/playout.go)
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: PlayoutDelayURI}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(m, ir); err != nil {
		return nil, err
	}
	ir.Add(playoutDelayFactory{})
	return webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithSettingEngine(e.se), webrtc.WithInterceptorRegistry(ir)), nil
}

// Addr returns the actual ICE listen address (ip:port).
func (e *Engine) Addr() string { return e.addr }

// Close closes the ICE sockets.
func (e *Engine) Close() {
	e.udp.Close()
	e.tcp.Close()
}

// WriteFrame puts one access unit received from the helper into each peer's send queue (call it from a single
// goroutine). Each peer's own goroutine does the sending, so a slow peer does not block this.
func (e *Engine) WriteFrame(f *ipc.VideoFrame) {
	d := 33 * time.Millisecond
	if e.havePTS && f.PTSMicros > e.lastPTS {
		d = time.Duration(f.PTSMicros-e.lastPTS) * time.Microsecond
		if d > time.Second {
			d = time.Second
		}
	}
	e.lastPTS, e.havePTS = f.PTSMicros, true

	e.mu.Lock()
	peers := make([]*Peer, 0, len(e.peers))
	for p := range e.peers {
		peers = append(peers, p)
	}
	e.mu.Unlock()
	s := media.Sample{Data: f.Data, Duration: d}
	for _, p := range peers {
		p.video.enqueue(s, f.Keyframe)
	}
}

func (e *Engine) register(p *Peer) {
	e.mu.Lock()
	e.peers[p] = struct{}{}
	e.mu.Unlock()
}

func (e *Engine) unregister(p *Peer) {
	e.mu.Lock()
	delete(e.peers, p)
	e.mu.Unlock()
}
