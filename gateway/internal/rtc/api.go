// Package rtc は Pion WebRTC の設定、ピアごとの映像トラックと送信キュー、DataChannel の処理を担う。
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

	"github.com/jyz002xyz/y2-remote/ipc"
)

// h264Cap は profile-level-id に対応する H.264 のコーデック。
func h264Cap(profileLevelID string) webrtc.RTPCodecCapability {
	return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264Fmtp(profileLevelID)}
}

// Engine は全ピアで共有する WebRTC の API と ICE ソケット。映像トラックと送信キューはピアごとに持つ。
type Engine struct {
	se   webrtc.SettingEngine // ICE のソケット（mux）は全ピアで共有する
	addr string

	udp net.PacketConn
	tcp net.Listener

	mu    sync.Mutex
	peers map[*Peer]struct{}

	// WriteFrame からのみ触る（単一ゴルーチン）
	lastPTS uint64
	havePTS bool
}

// NewEngine は ICE を ip:port の UDP と TCP に限定した WebRTC API を作る。
// ホスト候補は ip のものだけ（ip がループバックならループバック候補を含める）。mDNS 候補は生成しない。
// ip の妥当性（ループバックか Tailscale のアドレス帯）は呼び出し側で検証すること。
func NewEngine(ip net.IP, port int) (*Engine, error) {
	if ip == nil {
		return nil, fmt.Errorf("ICE の IP が指定されていません")
	}
	addr := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	udpNet, tcpNet := "udp4", "tcp4"
	types := []webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4}
	if ip.To4() == nil {
		udpNet, tcpNet = "udp6", "tcp6"
		types = []webrtc.NetworkType{webrtc.NetworkTypeUDP6, webrtc.NetworkTypeTCP6}
	}
	udp, err := net.ListenPacket(udpNet, addr)
	if err != nil {
		return nil, fmt.Errorf("ICE UDP を開けません: %w", err)
	}
	tcp, err := net.Listen(tcpNet, addr)
	if err != nil {
		udp.Close()
		return nil, fmt.Errorf("ICE TCP を開けません: %w", err)
	}

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(ip.IsLoopback())
	se.SetIPFilter(func(c net.IP) bool { return c.Equal(ip) })
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes(types)
	se.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udp))
	se.SetICETCPMux(webrtc.NewICETCPMux(nil, tcp, 64))

	e := &Engine{
		se:    se,
		addr:  addr,
		udp:   udp,
		tcp:   tcp,
		peers: map[*Peer]struct{}{},
	}
	if _, err := e.newAPI(DefaultProfileLevelID); err != nil {
		udp.Close()
		tcp.Close()
		return nil, err
	}
	return e, nil
}

// newAPI は profile-level-id の H.264 だけを持つ WebRTC API を作る。profile-level-id は実際のストリームの SPS で
// 決まり、ピアごとに異なりうるので、API（MediaEngine）はピアごとに作る（ICE のソケットは共有）。
func (e *Engine) newAPI(profileLevelID string) (*webrtc.API, error) {
	m := &webrtc.MediaEngine{}
	fb := []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}}
	c := h264Cap(profileLevelID)
	c.RTCPFeedback = fb
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: c, PayloadType: 102}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	// playout-delay：クライアントが offer に入れたときだけ合意する（rtc/playout.go）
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

// Addr は ICE の実際の待ち受けアドレス（ip:port）を返す。
func (e *Engine) Addr() string { return e.addr }

// Close は ICE 用のソケットを閉じる。
func (e *Engine) Close() {
	e.udp.Close()
	e.tcp.Close()
}

// WriteFrame はヘルパーから届いた 1 アクセスユニットを各ピアの送信キューへ入れる（単一ゴルーチンから呼ぶこと）。
// 送信は各ピアのゴルーチンが行うので、遅いピアがあってもここは詰まらない。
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
