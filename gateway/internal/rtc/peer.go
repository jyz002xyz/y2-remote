package rtc

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/bits"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// DataChannel labels (docs/ARCHITECTURE.md)
const (
	LabelMotion  = "motion"  // pointer motion only. Ordered, no retransmission
	LabelInput   = "input"   // buttons, wheel, keys, committed text, release_all. Reliable, ordered, sequence-numbered
	LabelControl = "control" // control. Reliable, ordered
	// LabelCursor carries the host cursor state (gateway -> client only). Ordered, no retransmission (each new
	// state overwrites the previous one). The client creates it; the gateway only sends on it (messages from the
	// client are discarded). Added 2026-12-15
	LabelCursor = "cursor"
)

// Per-session (per-peer) input rate limits (messages/second; burst is one second's worth)
const (
	MotionRate = 240
	InputRate  = 100
)

// Maximum size of a DataChannel message from the client (large enough for 1024 bytes of TEXT even after JSON escaping)
const maxDCMessage = 8 << 10

const maxHeldKeys = 32

// Rate of reports of exceptions raised in the client's input handling (control client_error), in reports/second
// (burst of 5). They are only for checking exception names, so many are not needed. Excess reports are discarded
// and only their count is logged on disconnect
const (
	ClientErrorRate  = 1
	ClientErrorBurst = 5
)

// Rate of client event notifications (control client_event), in events/second (burst of 10).
// They are the reason for connecting, page visibility changes and the reason the client disconnects itself, so
// many are not needed
const (
	ClientEventRate  = 2
	ClientEventBurst = 10
)

// Rate of the other control messages (keyframe_request, set_video, set_text_method, set_cursor_mode), in
// messages/second (burst of 40). They follow the user's actions or a decoding problem, so a client does not need more.
// Messages over the limit are dropped
const (
	ControlRate  = 20
	ControlBurst = 40
)

// Limits on release_all requests when no input was sent since the last one (the page sends one when it is hidden or
// loses the focus; after input they always pass), and on text messages of the clipboard channel (a few per transfer)
const (
	ReleaseRate      = 5
	ReleaseBurst     = 20
	ClipMessageRate  = 50
	ClipMessageBurst = 200
)

// maxRejectedChannels is how many DataChannels that fit no known use are refused before the connection is closed.
const maxRejectedChannels = 16

// MaxCandidates is the most ICE candidates accepted from the client per connection. A browser sends one per network
// address and protocol, far fewer than this. The connection is ended when it sends more
const MaxCandidates = 100

// ErrTooManyCandidates means that the client sent more than MaxCandidates ICE candidates.
var ErrTooManyCandidates = errors.New("too many ICE candidates")

// ClientEvents are the events a client may report with control client_event (and as the reason when closing the
// WebSocket). Anything else is rejected (strings from the client are never written to the log as is).
//   - connect_*: why this connection was started (first connection, automatic reconnect after a disconnect, the
//     "Reconnect" button, the page being restored)
//   - page_*: the page was hidden or became visible again (e.g. switching apps on an iPhone; the connection stays)
//   - close_*: why the client disconnects itself (the "Reconnect" button, the page being unloaded, logout, WebRTC failure)
var ClientEvents = map[string]bool{
	"connect_initial": true, "connect_retry": true, "connect_reconnect": true, "connect_pageshow": true,
	"page_hidden": true, "page_visible": true,
	"close_reconnect": true, "close_pagehide": true, "close_logout": true, "close_failed": true,
}

// IsCloseEvent reports whether ev is a reason for the client disconnecting itself (close_*).
func IsCloseEvent(ev string) bool { return ClientEvents[ev] && strings.HasPrefix(ev, "close_") }

// Sink is where a peer sends things for the helper (implemented by gateway/internal/ipc.Link).
type Sink interface {
	Send(m ipc.Message) error
	RequestKeyframe()
}

// KeySink is implemented by a Sink that tells the helper where each KEY comes from (CONTROL key_source; ipc.Link).
type KeySink interface {
	SendKey(k *ipc.Key, source string) error
}

// sendInput sends an input message to the helper; a KEY goes with its source when the sink supports it.
func (p *Peer) sendInput(src string, m ipc.Message) error {
	if k, ok := m.(*ipc.Key); ok {
		if ks, ok := p.sink.(KeySink); ok {
			source := ipc.KeySourceDirect
			if isKeyField(src) {
				source = ipc.KeySourceKeyField
			}
			return ks.SendKey(k, source)
		}
	}
	return p.sink.Send(m)
}

// Hooks receive notifications of peer events. Any of them may be nil.
type Hooks struct {
	OnCandidate   func(webrtc.ICECandidateInit)         // gateway-side ICE candidate
	OnState       func(webrtc.PeerConnectionState)      // connection state change
	OnControlOpen func()                                // control channel opened (to send the initial state)
	OnReleaseAll  func(reason string)                   // release_all was sent to the helper
	OnDTLS        func(remote, offered string, ok bool) // remote certificate fingerprint when DTLS is established
	OnICEState    func(webrtc.ICEConnectionState)       // ICE connection state change (to record why a connection ended)
	OnClientEvent func(event string)                    // client event notification (client_event; one of ClientEvents)
	OnCursorOpen  func()                                // cursor channel opened (to send the last cursor state)
	// OnResumeTimeout: the page did not answer input_hold, and the connection has to be ended (nil: the peer closes itself)
	OnResumeTimeout func()
	TextMethod      func() string // how the helper currently enters committed text (ipc.TextMethod*; "" if unknown)
	// HelperCounts reports whether the helper counts keys and committed text itself (capability input_counts). Then
	// the peer neither counts them nor writes its per-input debug line for them (docs/SECURE-INPUT.md section 2)
	HelperCounts func() bool
	// ClipPolicy returns the server's clipboard policy (both lists empty when the helper cannot share the clipboard).
	// nil means clipboard sharing is off
	ClipPolicy func() ipc.ClipPolicy
	// OnSound: the page asked for the host's sound, or no longer wants it (also when the connection ends)
	OnSound func(on bool)
	// OnScreen: the page asks for another size of the host's screen (0 x 0: the usual one)
	OnScreen func(w, h int)
	// OnWatchField: the page wants to know when a text field of the host has the focus, or no longer
	// (WatchesField; also when the connection ends)
	OnWatchField func()
	// OnTerminal: the page opened the channel of a terminal; called in a goroutine of its own. nil: there are none, and
	// the channel is refused like any unknown one
	OnTerminal func(*TermChannel)
}

// SrcKeyField and SrcKeyFieldStart are the src of keys from the field that sends its content as key input
// (passwords etc.; web/keyinput.js). The client tags the first key of one send with SrcKeyFieldStart and the rest
// with SrcKeyField. Nothing about this path is recorded: not the content, the number of characters, or the
// number of keys (so that password lengths are not left behind; 2026-12-18). It is not written even to the
// -debug log, and InputCounts counts only the number of sends (key-downs with SrcKeyFieldStart).
const (
	SrcKeyField      = "keyfield"
	SrcKeyFieldStart = "keyfield.start"
)

func isKeyField(src string) bool { return src == SrcKeyField || src == SrcKeyFieldStart }

// InputCounts are the per-path counts of input sent to the helper over one connection (written to the
// disconnect line of the audit log). They hold no input content, no per-event timestamps and no key identities.
type InputCounts struct {
	Keys              uint64 `json:"keys"`                         // key input (number of key-downs, excluding the key-input field)
	KeyFieldSends     uint64 `json:"keyfield_sends"`               // number of sends from the key-input field (characters and keys are not counted)
	TextIBus          uint64 `json:"text_ibus"`                    // number of committed texts (IBus)
	TextIBusChars     uint64 `json:"text_ibus_chars"`              // total characters in them
	TextClipboard     uint64 `json:"text_clipboard"`               // number of committed texts (clipboard)
	TextClipboardChar uint64 `json:"text_clipboard_chars"`         // total characters in them
	TextUnknown       uint64 `json:"text_unknown,omitempty"`       // number of committed texts with an unknown method (when the helper did not report it)
	TextUnknownChars  uint64 `json:"text_unknown_chars,omitempty"` // total characters in them
	Buttons           uint64 `json:"buttons"`                      // number of pointer button presses
	Wheels            uint64 `json:"wheels"`                       // number of wheel events
}

// Stats are per-peer drop and error statistics.
type Stats struct {
	VideoDropped  uint64 `json:"video_dropped"`  // video frames dropped due to backpressure
	MotionDropped uint64 `json:"motion_dropped"` // motion dropped by the rate limit
	InputDropped  uint64 `json:"input_dropped"`  // input dropped by the rate limit
	SeqErrors     uint64 `json:"seq_errors"`     // input dropped because of a sequence gap or regression
}

// Peer is the PeerConnection for one client.
type Peer struct {
	watchField atomic.Bool // the last watch_field

	engine *Engine
	pc     *webrtc.PeerConnection
	sink   Sink
	log    *slog.Logger
	hooks  Hooks
	video  *videoQueue

	motionRL *ratelimit.Bucket
	inputRL  *ratelimit.Bucket
	errorRL  *ratelimit.Bucket // client_error reports
	eventRL  *ratelimit.Bucket // client_event notifications
	ctrlRL   *ratelimit.Bucket // the other control messages

	releaseRL *ratelimit.Bucket // release_all requests with no input since the last one
	clipRL    *ratelimit.Bucket // text messages on the clipboard channel
	rejected  atomic.Int32      // DataChannels refused

	candidates atomic.Int32 // ICE candidates received from the client

	mu        sync.Mutex
	channels  map[string]*webrtc.DataChannel
	heldKeys  map[string]bool
	buttons   uint8
	lastSeq   uint64
	seqErrors uint64
	dirty     bool // whether input was sent to the helper since the last release_all
	halted    bool // nothing from the client is passed on any more (Halt, Close)
	closed    bool
	hold      inputHold // after an interruption: input is discarded until the page marks where the old input ends (hold.go)
	offerFP   string
	plid      string // video profile-level-id (written to the answer's fmtp)
	logAt     map[string]time.Time
	counts    InputCounts // counts of input sent to the helper (guarded by mu)

	// lastInput is the time (with the monotonic clock) of the last input from the client (a parseable message on the
	// motion or input channel). Used to decide the idle disconnect (server idle). Input dropped by the rate limit
	// still counts as activity
	lastInput atomic.Pointer[time.Time]

	// clip follows clipboard transfers (clipboard.go). clipDone is closed when the peer closes (stops the stall
	// check); clipSleep waits for the pacing of client -> host chunks (replaced in tests)
	clip      *ClipTracker
	copyByTap bool // CopyByTapOnly
	clipDone  chan struct{}
	clipSleep func(time.Duration)

	resumeTimeout time.Duration // resumeTimeout (replaced in tests)

	allowSound bool        // AllowSound
	sound      *soundTrack // the host's sound (nil: not offered or not allowed; guarded by mu; sound.go)

	term *TermChannel // the terminal (nil: none; guarded by mu; terminal.go)
}

// offClipPolicy is the policy when the server gives none: nothing is shared.
func offClipPolicy() ipc.ClipPolicy {
	return ipc.ClipPolicy{ToHost: []string{}, ToClient: []string{}, MaxText: 1, MaxImage: 1, MaxFile: 1, MaxFiles: 1,
		MaxTotal: 1, Rate: ipc.MinClipRate}
}

// newClipTracker creates the peer's clipboard tracker from the server's policy.
func newClipTracker(hooks Hooks) *ClipTracker {
	pol := offClipPolicy()
	if hooks.ClipPolicy != nil {
		pol = hooks.ClipPolicy()
	}
	return NewClipTracker(pol, nil)
}

// NewPeer calls NewPeerH264 with DefaultProfileLevelID.
func (e *Engine) NewPeer(sink Sink, log *slog.Logger, hooks Hooks) (*Peer, error) {
	return e.NewPeerH264(DefaultProfileLevelID, sink, log, hooks)
}

// NewPeerH264 creates a PeerConnection with its own video track and send queue.
// profileLevelID (derived from the actual stream's SPS by ProfileLevelID) is used for H.264 in the SDP.
func (e *Engine) NewPeerH264(profileLevelID string, sink Sink, log *slog.Logger, hooks Hooks) (*Peer, error) {
	api, err := e.newAPI(profileLevelID)
	if err != nil {
		return nil, err
	}
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	track, err := webrtc.NewTrackLocalStaticSample(h264Cap(profileLevelID), "video", "y2-remote")
	if err != nil {
		pc.Close()
		return nil, err
	}
	sender, err := pc.AddTrack(track)
	if err != nil {
		pc.Close()
		return nil, err
	}
	p := &Peer{
		engine: e, pc: pc, sink: sink, log: log, hooks: hooks,
		motionRL: ratelimit.New(MotionRate, 0),
		inputRL:  ratelimit.New(InputRate, 0),
		errorRL:  ratelimit.New(ClientErrorRate, ClientErrorBurst),
		eventRL:  ratelimit.New(ClientEventRate, ClientEventBurst),
		ctrlRL:   ratelimit.New(ControlRate, ControlBurst),

		releaseRL: ratelimit.New(ReleaseRate, ReleaseBurst),
		clipRL:    ratelimit.New(ClipMessageRate, ClipMessageBurst),

		channels: map[string]*webrtc.DataChannel{},
		heldKeys: map[string]bool{},
		logAt:    map[string]time.Time{},
		plid:     profileLevelID,
		clip:     newClipTracker(hooks),
		clipDone: make(chan struct{}),

		resumeTimeout: resumeTimeout,
	}
	p.video = newVideoQueue(track, sink.RequestKeyframe)
	go p.readRTCP(sender)

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil && hooks.OnCandidate != nil {
			hooks.OnCandidate(c.ToJSON())
		}
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		log.Info("WebRTC connection state", "state", s.String())
		if s == webrtc.PeerConnectionStateConnected {
			// a new peer cannot decode video until a keyframe arrives
			sink.RequestKeyframe()
			go p.reportDTLS(sender)
		}
		p.followState(s, pc.ConnectionState) // before the hook, which releases what is held down
		if hooks.OnState != nil {
			hooks.OnState(s)
		}
	})
	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		log.Info("ICE connection state", "state", s.String())
		if hooks.OnICEState != nil {
			hooks.OnICEState(s)
		}
	})
	pc.OnDataChannel(p.acceptDataChannel)
	pc.SCTP().Transport().ICETransport().OnSelectedCandidatePairChange(func(pair *webrtc.ICECandidatePair) {
		if pair == nil || pair.Remote == nil {
			return
		}
		if a, err := netip.ParseAddr(pair.Remote.Address); err == nil {
			e.tcpLimit.use(netip.AddrPortFrom(a.Unmap().WithZone(""), pair.Remote.Port))
		}
	})
	e.register(p)
	return p, nil
}

var fingerprintRE = regexp.MustCompile(`(?mi)^a=fingerprint:sha-256 ([0-9A-F:]+)\s*$`)

// HandleOffer applies the client's offer and returns the answer.
// The offer must come only from the authenticated /ws (a precondition of the DTLS binding; docs/ARCHITECTURE.md).
func (p *Peer) HandleOffer(sdp string) (string, error) {
	if m := fingerprintRE.FindStringSubmatch(sdp); m != nil {
		p.mu.Lock()
		p.offerFP = strings.ToUpper(m[1])
		p.mu.Unlock()
	}
	if err := p.addSound(sdp); err != nil {
		return "", err
	}
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		return "", err
	}
	ans, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return "", err
	}
	if err := p.pc.SetLocalDescription(ans); err != nil {
		return "", err
	}
	// Pion does not accept a modified SDP in SetLocalDescription, so only the text returned to the client is
	// rewritten (Pion's sending side does not use the fmtp level)
	return SetAnswerLevel(p.pc.LocalDescription().SDP, p.plid), nil
}

// reportDTLS checks the fingerprint of the established DTLS remote certificate against the offer's a=fingerprint
// and reports the result. Pion verifies it as well (verification is not disabled), so a mismatch here should
// never happen, but the connection is closed just in case.
func (p *Peer) reportDTLS(sender *webrtc.RTPSender) {
	dt := sender.Transport()
	if dt == nil {
		return
	}
	cert := dt.GetRemoteCertificate()
	if len(cert) == 0 {
		return
	}
	fp := Fingerprint(cert)
	p.mu.Lock()
	offered := p.offerFP
	p.mu.Unlock()
	ok := offered != "" && fp == offered
	if p.hooks.OnDTLS != nil {
		p.hooks.OnDTLS(fp, offered, ok)
	}
	if !ok {
		p.log.Error("DTLS remote certificate does not match the offer fingerprint; disconnecting")
		p.Close()
	}
}

// Fingerprint returns the SHA-256 fingerprint of a DER certificate in the same format as SDP (uppercase hex,
// colon-separated).
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	var b strings.Builder
	for i, c := range sum {
		if i > 0 {
			b.WriteByte(':')
		}
		fmt.Fprintf(&b, "%02X", c)
	}
	return b.String()
}

// AddCandidate adds an ICE candidate from the client.
func (p *Peer) AddCandidate(c webrtc.ICECandidateInit) error {
	if p.candidates.Add(1) > MaxCandidates {
		return ErrTooManyCandidates
	}
	return p.pc.AddICECandidate(c)
}

// SendControl sends JSON to the client on the control channel (dropped if it is not open).
func (p *Peer) SendControl(v any) { p.sendJSON(LabelControl, v) }

// SendControlArrived is SendControl that calls arrived once the client's device has acknowledged the message (never if
// it was dropped or the connection ends before).
func (p *Peer) SendControlArrived(v any, arrived func()) {
	dc := p.sendJSON(LabelControl, v)
	if dc == nil {
		return
	}
	// The buffered amount counts what was sent and not acknowledged yet, so at 0 the message has arrived. The handler
	// is set after sending: an earlier 0 would say nothing about it
	var once sync.Once
	dc.SetBufferedAmountLowThreshold(0)
	dc.OnBufferedAmountLow(func() { once.Do(arrived) })
	if dc.BufferedAmount() == 0 {
		once.Do(arrived)
	}
}

// SendCursor sends JSON to the client on the cursor channel (dropped if it is not open).
func (p *Peer) SendCursor(v any) { p.sendJSON(LabelCursor, v) }

// maxNoticeBuffered is how much may wait for the client on the control or the cursor channel before messages are
// dropped.
const maxNoticeBuffered = 4 << 20

// sendJSON returns the channel the message was sent on, or nil if it was dropped.
func (p *Peer) sendJSON(label string, v any) *webrtc.DataChannel {
	p.mu.Lock()
	dc := p.channels[label]
	p.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return nil
	}
	// Normally nothing waits here. A client that does not read must not make the gateway hold ever more messages
	if dc.BufferedAmount() > maxNoticeBuffered {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	if err := dc.SendText(string(b)); err != nil {
		return nil
	}
	return dc
}

// Stats returns the drop and error statistics.
func (p *Peer) Stats() Stats {
	p.mu.Lock()
	se := p.seqErrors
	p.mu.Unlock()
	return Stats{
		VideoDropped:  p.video.Dropped(),
		MotionDropped: p.motionRL.Dropped(),
		InputDropped:  p.inputRL.Dropped(),
		SeqErrors:     se,
	}
}

// InputCounts returns the per-path counts of input sent to the helper over this connection.
func (p *Peer) InputCounts() InputCounts {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.counts
}

// LastInput returns the time of the last input from the client (including pointer motion), or the zero time if there
// has been none.
func (p *Peer) LastInput() time.Time {
	if t := p.lastInput.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

// Close releases held input (release_all) and then closes the connection.
func (p *Peer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.halted = true
	p.mu.Unlock()

	p.endSound()
	p.setWatchField(false)
	p.closeTerminal()
	p.releaseAll("peer closed")
	if p.clip != nil {
		p.flushClip(p.clip.Close()) // running transfers are aborted towards the helper (disconnected)
	}
	if p.clipDone != nil {
		close(p.clipDone)
	}
	if n := p.errorRL.Dropped(); n > 0 {
		p.log.Info("client exception reports dropped by rate limit", "count", n)
	}
	p.engine.unregister(p)
	p.video.close()
	_ = p.pc.Close()
}

// Halt stops the exchange with the client at once, before it is told why and the connection is closed: input is
// ignored from here on, what is held is released, and no more video or clipboard content is sent.
func (p *Peer) Halt() {
	p.mu.Lock()
	if p.halted {
		p.mu.Unlock()
		return
	}
	p.halted = true
	p.mu.Unlock()
	p.endSound()
	p.setWatchField(false)
	p.closeTerminal()
	p.releaseAll("disconnecting")
	if p.clip != nil {
		p.flushClip(p.clip.Close())
	}
	if p.engine != nil {
		p.engine.unregister(p)
	}
}

// ReleaseAll releases everything the client holds down, for example when it stops responding. A client that comes
// back presses its keys again.
func (p *Peer) ReleaseAll(reason string) { p.releaseAll(reason) }

// releaseAll sends release_all to the helper. It does nothing if no input was sent since the previous release_all.
func (p *Peer) releaseAll(reason string) {
	p.mu.Lock()
	if !p.dirty {
		p.mu.Unlock()
		return
	}
	p.dirty = false
	clear(p.heldKeys)
	p.buttons = 0
	p.mu.Unlock()

	if err := p.sink.Send(&ipc.Control{Kind: ipc.CtrlReleaseAll}); err != nil {
		p.log.Warn("cannot send release_all", "reason", reason, "err", err)
	}
	p.log.Info("release_all sent", "reason", reason)
	if p.hooks.OnReleaseAll != nil {
		p.hooks.OnReleaseAll(reason)
	}
}

func (p *Peer) readRTCP(s *webrtc.RTPSender) {
	for {
		pkts, _, err := s.ReadRTCP()
		if err != nil {
			return
		}
		for _, pkt := range pkts {
			switch pkt.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				p.sink.RequestKeyframe()
			}
		}
	}
}

// expectedReliability checks the reliability settings required for each label.
func expectedReliability(dc *webrtc.DataChannel) error {
	if !dc.Ordered() {
		return errors.New("ordered=false is not accepted")
	}
	if dc.MaxPacketLifeTime() != nil {
		return errors.New("maxPacketLifeTime is not accepted")
	}
	mr := dc.MaxRetransmits()
	switch dc.Label() {
	case LabelMotion, LabelCursor:
		if mr == nil || *mr != 0 {
			return fmt.Errorf("%s requires maxRetransmits=0", dc.Label())
		}
	case LabelInput, LabelControl, LabelClipboard, LabelTerminal:
		if mr != nil {
			return errors.New("maxRetransmits cannot be set on a reliable channel")
		}
	default:
		return errUnknownLabel
	}
	return nil
}

var errUnknownLabel = errors.New("unknown label")

// rejectDataChannel refuses dc. The label of an unknown channel is not logged (it is a string from the client).
func (p *Peer) rejectDataChannel(dc *webrtc.DataChannel, err error) {
	label := dc.Label()
	switch label {
	case LabelMotion, LabelInput, LabelControl, LabelCursor, LabelClipboard:
	default:
		label = "other"
	}
	p.warnThrottled("reject", "DataChannel rejected", "label", label, "err", err)
	_ = dc.Close()
	if p.rejected.Add(1) == maxRejectedChannels {
		p.log.Warn("too many rejected DataChannels; closing the connection")
		go p.Close()
	}
}

func (p *Peer) acceptDataChannel(dc *webrtc.DataChannel) {
	label := dc.Label()
	err := expectedReliability(dc)
	if err == nil && label == LabelTerminal && p.hooks.OnTerminal == nil {
		err = errUnknownLabel
	}
	if err != nil {
		p.rejectDataChannel(dc, err)
		return
	}
	p.mu.Lock()
	if p.channels[label] != nil {
		p.mu.Unlock()
		p.rejectDataChannel(dc, errors.New("duplicate label"))
		return
	}
	p.channels[label] = dc
	p.mu.Unlock()
	// Log acceptance and the first message to help diagnose input not arriving on real devices (content is not logged)
	p.log.Info("DataChannel accepted", "label", label)
	var first sync.Once

	switch label {
	case LabelControl:
		dc.OnOpen(func() {
			if p.hooks.OnControlOpen != nil {
				p.hooks.OnControlOpen()
			}
		})
	case LabelInput:
		// do not leave anything held down when the input channel closes
		dc.OnClose(func() { p.releaseAll("input DataChannel closed") })
	case LabelCursor:
		dc.OnOpen(func() {
			if p.hooks.OnCursorOpen != nil {
				p.hooks.OnCursorOpen()
			}
		})
	case LabelClipboard:
		p.clip.setBuffered(dc.BufferedAmount)
		dc.OnOpen(func() {
			p.flushClip(p.clip.Open())
			go p.watchClipStall()
		})
	case LabelTerminal:
		p.openTerminal(dc)
	}
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		first.Do(func() { p.log.Info("first DataChannel message received", "label", label) })
		if err := p.handle(label, msg); err != nil {
			p.warnThrottled(label, "client input discarded", "channel", label, "err", err)
		}
	})
}

// warnThrottled logs at most once per second per key.
func (p *Peer) warnThrottled(key, msg string, args ...any) {
	p.mu.Lock()
	now := time.Now()
	logIt := now.Sub(p.logAt[key]) > time.Second
	if logIt {
		p.logAt[key] = now
	}
	p.mu.Unlock()
	if logIt {
		p.log.Warn(msg, args...)
	}
}

func (p *Peer) handle(label string, msg webrtc.DataChannelMessage) error {
	p.mu.Lock()
	halted := p.halted
	p.mu.Unlock()
	if halted {
		return nil
	}
	if label == LabelCursor {
		return errors.New("the cursor channel is send-only from the gateway")
	}
	if label == LabelClipboard {
		// Its errors are the fixed ErrClip* values: nothing about the transfer reaches the log
		return p.handleClip(msg.Data, msg.IsString)
	}
	if label == LabelTerminal {
		return p.handleTerminal(msg)
	}
	if !msg.IsString {
		return errors.New("only text messages are accepted")
	}
	if len(msg.Data) > maxDCMessage {
		return fmt.Errorf("message too large (%d bytes)", len(msg.Data))
	}
	m, meta, err := ParseClientMessage(label, msg.Data)
	if err != nil {
		return err
	}
	if meta.ClientError != nil {
		p.reportClientError(meta.ClientError)
		return nil
	}
	if meta.ClientEvent != "" {
		p.reportClientEvent(meta.ClientEvent)
		return nil
	}
	if meta.Resume != 0 {
		return p.resume(meta.Seq, meta.Resume)
	}
	if (label == LabelMotion || label == LabelInput) && !isReleaseAll(m) {
		// For the idle disconnect decision (content is not inspected). release_all is not counted because the
		// client sends it automatically, e.g. when the page is hidden
		now := time.Now()
		p.lastInput.Store(&now)
	}
	helperCounts := p.hooks.HelperCounts != nil && p.hooks.HelperCounts()
	if meta.Src != "" && !isKeyField(meta.Src) && !(helperCounts && isKeyOrText(m)) {
		// For diagnosing the text input path (only with -debug). Input content (keys or characters) is not logged.
		// Input from the key-input field (passwords etc.) is not written, so that no per-event timestamps remain.
		// When the helper counts input (input_counts), keys and text are not written either: only the helper knows
		// whether they went to a secure input scene (docs/SECURE-INPUT.md)
		p.log.Debug("input path", "seq", meta.Seq, "t", inputKind(m), "src", meta.Src)
	}
	switch label {
	case LabelMotion:
		if !p.motionRL.Allow() {
			return nil // the drop count appears in Stats
		}
		p.mu.Lock()
		held := p.hold.held
		p.mu.Unlock()
		if held {
			return nil // it can wait in the browser too, until it is sent for the first time
		}
		return p.sendIfOpen(m)
	case LabelControl:
		if !p.ctrlRL.Allow() {
			return nil
		}
		switch c := m.(*ipc.Control); c.Kind {
		case ipc.CtrlKeyframeRequest:
			p.sink.RequestKeyframe()
			return nil
		case ipc.CtrlSetSound:
			p.setSound(*c.Active)
			return nil
		case ipc.CtrlSetScreen:
			if p.hooks.OnScreen != nil {
				p.hooks.OnScreen(c.Width, c.Height)
			}
			return nil
		case ipc.CtrlWatchField:
			p.setWatchField(*c.Active)
			return nil
		}
		return p.sendIfOpen(m)
	}
	return p.handleInput(meta.Seq, meta.Src, m, helperCounts)
}

// WatchesField reports whether the page wants to know when a text field of the host has the focus.
func (p *Peer) WatchesField() bool { return p.watchField.Load() }

// setWatchField handles watch_field from the page; false also when the connection ends.
func (p *Peer) setWatchField(on bool) {
	if p.watchField.Swap(on) != on && p.hooks.OnWatchField != nil {
		p.hooks.OnWatchField()
	}
}

func isKeyOrText(m ipc.Message) bool {
	switch m.(type) {
	case *ipc.Key, *ipc.Text:
		return true
	}
	return false
}

// reportClientError logs the name of an exception raised in the client's input handling (to diagnose the cause
// of tap problems). ParseClientMessage restricts the name and location to alphanumerics. Reports over the rate
// limit are discarded
func (p *Peer) reportClientError(ce *ClientError) {
	if !p.errorRL.Allow() {
		return
	}
	p.log.Warn("exception in client input handling", "where", ce.Where, "name", ce.Name)
}

// reportClientEvent logs and reports a client event (reason for connecting, page visibility, reason for
// disconnecting). ParseClientMessage restricts the event name to ClientEvents. Events over the rate limit are
// discarded
func (p *Peer) reportClientEvent(ev string) {
	if !p.eventRL.Allow() {
		return
	}
	p.log.Info("client event", "event", ev)
	if p.hooks.OnClientEvent != nil {
		p.hooks.OnClientEvent(ev)
	}
}

func isReleaseAll(m ipc.Message) bool {
	c, ok := m.(*ipc.Control)
	return ok && c.Kind == ipc.CtrlReleaseAll
}

func inputKind(m ipc.Message) string {
	switch v := m.(type) {
	case *ipc.Key:
		if v.Down {
			return "key down"
		}
		return "key up"
	case *ipc.Control:
		return v.Kind
	}
	return m.Type().String()
}

func (p *Peer) sendIfOpen(m ipc.Message) error {
	p.mu.Lock()
	halted := p.halted
	p.mu.Unlock()
	if halted {
		return nil
	}
	return p.sink.Send(m)
}

// handleInput checks an input channel message for sequence number, rate limit and pressed state, in that order,
// and sends it to the helper.
func (p *Peer) handleInput(seq uint64, src string, m ipc.Message, helperCounts bool) error {
	if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlReleaseAll {
		if err := p.checkSeq(seq); err != nil {
			return err
		}
		p.mu.Lock()
		if p.halted || p.hold.held || (!p.dirty && !p.releaseRL.Allow()) {
			p.mu.Unlock()
			return nil
		}
		p.dirty = true // an explicit request from the client is sent even if there was no input since the last one
		p.mu.Unlock()
		p.releaseAll("client request")
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.halted {
		return nil
	}
	if err := p.checkSeqLocked(seq); err != nil {
		return err
	}
	if p.hold.held {
		// Releases too: everything was released when the interruption was noticed
		p.hold.dropped = true
		return nil
	}
	// Releases of held keys and buttons are exempt from the rate limit (dropping them would leave them held; their
	// number is bounded by what is held)
	if !p.isRelease(m) && !p.inputRL.Allow() {
		return nil
	}
	prevButtons := p.buttons
	switch v := m.(type) {
	case *ipc.Key:
		if v.Down {
			if !p.heldKeys[v.Code] && len(p.heldKeys) >= maxHeldKeys {
				return errors.New("too many keys held at once")
			}
			p.heldKeys[v.Code] = true
		} else {
			delete(p.heldKeys, v.Code)
		}
	case *ipc.Button:
		p.buttons = v.Buttons
	}
	p.dirty = true
	// Send involves an IPC write (up to 2 seconds), but it is done with the lock held to keep input in order
	if err := p.sendInput(src, m); err != nil {
		return err
	}
	p.count(src, m, prevButtons, helperCounts)
	return nil
}

// count counts input sent to the helper per path (call with mu held). Content is only counted, never kept.
// With helperCounts, keys (other than sends of the key-input field) and committed text are counted by the helper.
func (p *Peer) count(src string, m ipc.Message, prevButtons uint8, helperCounts bool) {
	c := &p.counts
	if helperCounts && !isKeyField(src) && isKeyOrText(m) {
		return
	}
	switch v := m.(type) {
	case *ipc.Key:
		if isKeyField(src) {
			// For the key-input field, count only the number of sends (the first key-down). Keys and characters
			// are not counted
			if v.Down && src == SrcKeyFieldStart {
				c.KeyFieldSends++
			}
			return
		}
		if v.Down {
			c.Keys++
		}
	case *ipc.Text:
		n := uint64(utf8.RuneCountInString(v.Text))
		method := ""
		if p.hooks.TextMethod != nil {
			method = p.hooks.TextMethod()
		}
		switch method {
		case ipc.TextMethodIBus:
			c.TextIBus++
			c.TextIBusChars += n
		case ipc.TextMethodClipboard:
			c.TextClipboard++
			c.TextClipboardChar += n
		default:
			c.TextUnknown++
			c.TextUnknownChars += n
		}
	case *ipc.Button:
		c.Buttons += uint64(bits.OnesCount8(v.Buttons &^ prevButtons))
	case *ipc.Wheel:
		c.Wheels++
	}
}

func (p *Peer) isRelease(m ipc.Message) bool {
	switch v := m.(type) {
	case *ipc.Key:
		return !v.Down && p.heldKeys[v.Code]
	case *ipc.Button:
		return v.Buttons != p.buttons && v.Buttons&^p.buttons == 0
	}
	return false
}

func (p *Peer) checkSeq(seq uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checkSeqLocked(seq)
}

// checkSeqLocked checks that the sequence number is the previous one + 1.
// Regressions and duplicates are discarded (the baseline is unchanged). On a gap, the message is discarded and
// the baseline advances to that number (following messages pass).
func (p *Peer) checkSeqLocked(seq uint64) error {
	switch {
	case seq == p.lastSeq+1:
		p.lastSeq = seq
		return nil
	case seq <= p.lastSeq:
		p.seqErrors++
		return fmt.Errorf("%w: went backwards (expected %d, got %d)", errSeq, p.lastSeq+1, seq)
	default:
		p.seqErrors++
		err := fmt.Errorf("%w: gap (expected %d, got %d)", errSeq, p.lastSeq+1, seq)
		p.lastSeq = seq
		return err
	}
}

var errSeq = errors.New("sequence number error") // logged by the caller, at most once per second

// ---- Messages from the client (JSON) ----

type motionMsg struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
}

type inputMsg struct {
	Seq  *uint64  `json:"seq"`
	Src  string   `json:"src"` // which event it was sent from (keydown, beforeinput.insertText, compositionend, etc.)
	T    string   `json:"t"`
	X    *float64 `json:"x"`
	Y    *float64 `json:"y"`
	B    *uint8   `json:"b"`
	DX   int16    `json:"dx"`
	DY   int16    `json:"dy"`
	Code string   `json:"code"`
	Down *bool    `json:"down"`
	Mods uint8    `json:"mods"`
	Text string   `json:"text"`
	ID   *uint64  `json:"id"` // resume: the id of the input_hold it answers
}

type controlMsg struct {
	Type   string `json:"type"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	Where  string `json:"where"`  // client_error: the operation that raised the exception (setPointerCapture, etc.)
	Name   string `json:"name"`   // client_error: the exception name (NotFoundError, etc.)
	Method string `json:"method"` // set_text_method: how committed text is entered (ibus / clipboard)
	Event  string `json:"event"`  // client_event: the event (one of ClientEvents)
	Mode   string `json:"mode"`   // set_cursor_mode: how the cursor is drawn (client / embedded)
	Active *bool  `json:"active"` // set_sound: whether the host's sound is wanted
}

// Meta is the part of a client message that is not carried over IPC.
type Meta struct {
	Seq         uint64       // input sequence number (Conn.Send renumbers it on the IPC side)
	Src         string       // which event the input was sent from (optional; logged only with -debug)
	ClientError *ClientError // control client_error (the IPC message is nil in this case)
	ClientEvent string       // control client_event (the IPC message is nil in this case)
	Resume      uint64       // input resume: the id it answers (the IPC message is nil in this case)
}

// ClientError is a report of an exception raised in the client's input handling.
type ClientError struct {
	Where, Name string
}

// Strings allowed in exception reports and input paths. Restricted to alphanumerics so that strings from the
// client are never written to the log as is
var (
	errorNameRE  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,47}$`)
	errorWhereRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,31}$`)
	srcRE        = regexp.MustCompile(`^[a-z][A-Za-z]{0,23}(\.[a-z][A-Za-z]{0,39})?$`)
)

func unit(v *float64) (float32, error) {
	if v == nil {
		return 0, errors.New("x and y are required")
	}
	if *v < 0 || *v > 1 {
		return 0, fmt.Errorf("coordinate out of range (%v)", *v)
	}
	return float32(*v), nil
}

func xy(x, y *float64) (float32, float32, error) {
	fx, err := unit(x)
	if err != nil {
		return 0, 0, err
	}
	fy, err := unit(y)
	return fx, fy, err
}

// ParseClientMessage validates a DataChannel message from the client and converts it to an IPC message.
// For the input channel it also returns the sequence number and path in Meta.
// An input release_all is returned as ipc.Control{Kind: release_all}.
// A control client_error is not carried over IPC, so it is returned as a nil message with Meta.ClientError set.
func ParseClientMessage(label string, data []byte) (ipc.Message, Meta, error) {
	var m ipc.Message
	var meta Meta
	switch label {
	case LabelMotion:
		var v motionMsg
		if err := strictUnmarshal(data, &v); err != nil {
			return nil, Meta{}, err
		}
		x, y, err := xy(v.X, v.Y)
		if err != nil {
			return nil, Meta{}, err
		}
		m = &ipc.Motion{X: x, Y: y}
	case LabelInput:
		var v inputMsg
		if err := strictUnmarshal(data, &v); err != nil {
			return nil, Meta{}, err
		}
		if v.Seq == nil || *v.Seq == 0 {
			return nil, Meta{}, errors.New("seq (1 or greater) is required")
		}
		if v.Src != "" && !srcRE.MatchString(v.Src) {
			return nil, Meta{}, errors.New("invalid src format")
		}
		meta.Seq, meta.Src = *v.Seq, v.Src
		if v.T == "resume" {
			if v.ID == nil || *v.ID == 0 || v.Src != "" || v.X != nil || v.Y != nil || v.B != nil || v.DX != 0 || v.DY != 0 ||
				v.Code != "" || v.Down != nil || v.Mods != 0 || v.Text != "" {
				return nil, Meta{}, errors.New("resume needs an id of 1 or greater and nothing else")
			}
			return nil, Meta{Seq: meta.Seq, Resume: *v.ID}, nil
		}
		if v.ID != nil {
			return nil, Meta{}, errors.New("id belongs to resume only")
		}
		var err error
		if m, err = parseInput(&v, meta.Seq); err != nil {
			return nil, Meta{}, err
		}
	case LabelControl:
		var v controlMsg
		if err := strictUnmarshal(data, &v); err != nil {
			return nil, Meta{}, err
		}
		if (v.Type == ipc.CtrlSetSound || v.Type == ipc.CtrlWatchField) != (v.Active != nil) {
			return nil, Meta{}, errors.New("active belongs to set_sound and watch_field, which need it")
		}
		switch v.Type {
		case ipc.CtrlSetSound, ipc.CtrlWatchField:
			if v != (controlMsg{Type: v.Type, Active: v.Active}) {
				return nil, Meta{}, fmt.Errorf("%s has unrelated fields", v.Type)
			}
			m = &ipc.Control{Kind: v.Type, Active: v.Active}
		case ipc.CtrlSetScreen:
			if v != (controlMsg{Type: v.Type, Width: v.Width, Height: v.Height}) {
				return nil, Meta{}, errors.New("set_screen has unrelated fields")
			}
			m = &ipc.Control{Kind: v.Type, Width: v.Width, Height: v.Height}
		case "client_event":
			if v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Method != "" || v.Where != "" || v.Name != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("client_event has unrelated fields")
			}
			if !ClientEvents[v.Event] {
				return nil, Meta{}, errors.New("unknown client_event event")
			}
			return nil, Meta{ClientEvent: v.Event}, nil
		case "client_error":
			if v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Method != "" || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("client_error has unrelated fields")
			}
			if !errorWhereRE.MatchString(v.Where) || !errorNameRE.MatchString(v.Name) {
				return nil, Meta{}, errors.New("client_error where / name must be alphanumeric")
			}
			return nil, Meta{ClientError: &ClientError{Where: v.Where, Name: v.Name}}, nil
		case ipc.CtrlSetTextMethod:
			if v.Where != "" || v.Name != "" || v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("set_text_method has unrelated fields")
			}
			m = &ipc.Control{Kind: v.Type, Method: v.Method}
		case ipc.CtrlSetCursorMode:
			if v.Where != "" || v.Name != "" || v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Event != "" || v.Method != "" {
				return nil, Meta{}, errors.New("set_cursor_mode has unrelated fields")
			}
			m = &ipc.Control{Kind: v.Type, Mode: v.Mode}
		case ipc.CtrlKeyframeRequest, ipc.CtrlSetVideo:
			if v.Where != "" || v.Name != "" || v.Method != "" || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, fmt.Errorf("%s has unrelated fields", v.Type)
			}
			m = &ipc.Control{Kind: v.Type, Width: v.Width, Height: v.Height, FPS: v.FPS}
		default:
			return nil, Meta{}, errors.New("control type cannot be sent by the client")
		}
	default:
		return nil, Meta{}, errors.New("unknown channel")
	}
	if err := m.Validate(); err != nil {
		// Validate's text can quote the value, which is a string from the client
		return nil, Meta{}, fmt.Errorf("invalid value in a %s message", inputKind(m))
	}
	return m, meta, nil
}

// parseInput converts an input message by type. It rejects fields unrelated to the type.
func parseInput(v *inputMsg, seq uint64) (ipc.Message, error) {
	hasXY := v.X != nil || v.Y != nil
	hasKey := v.Code != "" || v.Down != nil || v.Mods != 0
	hasWheel := v.DX != 0 || v.DY != 0
	extra := func(bad bool) error {
		if bad {
			return fmt.Errorf("%s has unrelated fields", v.T)
		}
		return nil
	}
	s := ipc.Seq{N: seq}
	switch v.T {
	case "button":
		if err := extra(hasKey || hasWheel || v.Text != ""); err != nil {
			return nil, err
		}
		if v.B == nil {
			return nil, errors.New("b is required")
		}
		x, y, err := xy(v.X, v.Y)
		if err != nil {
			return nil, err
		}
		return &ipc.Button{Seq: s, X: x, Y: y, Buttons: *v.B}, nil
	case "wheel":
		if err := extra(hasKey || v.B != nil || v.Text != ""); err != nil {
			return nil, err
		}
		x, y, err := xy(v.X, v.Y)
		if err != nil {
			return nil, err
		}
		return &ipc.Wheel{Seq: s, X: x, Y: y, DX: v.DX, DY: v.DY}, nil
	case "key":
		if err := extra(hasXY || hasWheel || v.B != nil || v.Text != ""); err != nil {
			return nil, err
		}
		if v.Down == nil {
			return nil, errors.New("down is required")
		}
		return &ipc.Key{Seq: s, Code: v.Code, Down: *v.Down, Mods: v.Mods}, nil
	case "text":
		if err := extra(hasXY || hasWheel || hasKey || v.B != nil); err != nil {
			return nil, err
		}
		return &ipc.Text{Seq: s, Text: v.Text}, nil
	case "release_all":
		if err := extra(hasXY || hasWheel || hasKey || v.B != nil || v.Text != ""); err != nil {
			return nil, err
		}
		return &ipc.Control{Kind: ipc.CtrlReleaseAll}, nil
	}
	return nil, errors.New("unknown input type")
}

func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		// The decoder's text can quote the message, which is a string from the client
		var te *json.UnmarshalTypeError
		var se *json.SyntaxError
		switch {
		case errors.As(err, &te):
			return fmt.Errorf("cannot parse JSON: wrong type at byte %d", te.Offset)
		case errors.As(err, &se), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return errors.New("cannot parse JSON: syntax error")
		}
		return errors.New("cannot parse JSON: unknown field or invalid value")
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("extra data after JSON")
	}
	return nil
}
