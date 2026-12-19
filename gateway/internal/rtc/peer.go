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

// DataChannel のラベル（docs/ARCHITECTURE.md）
const (
	LabelMotion  = "motion"  // ポインタ移動のみ。順序あり・再送なし
	LabelInput   = "input"   // ボタン・ホイール・キー・確定テキスト・release_all。信頼性あり・順序あり・通し番号つき
	LabelControl = "control" // 制御。信頼性あり・順序あり
	// LabelCursor はホストのカーソルの状態（ゲートウェイ → クライアントだけ）。順序あり・再送なし（新しい状態で上書きされるため）。
	// クライアントが作り、ゲートウェイは送るだけ（クライアントからのメッセージは捨てる）。2026-12-15 追加
	LabelCursor = "cursor"
)

// セッション（ピア）ごとの入力レートの上限（メッセージ/秒。バーストは 1 秒分）
const (
	MotionRate = 240
	InputRate  = 100
)

// クライアントからの DataChannel メッセージの上限（TEXT 1024 バイトを JSON でエスケープしても収まる大きさ）
const maxDCMessage = 8 << 10

const maxHeldKeys = 32

// クライアントの入力処理で起きた例外の報告（control の client_error）のレート（件/秒。バーストは 5 件）。
// 例外名の確認用で、多数は要らない。超過分は捨て、切断時に件数だけ記録する
const (
	ClientErrorRate  = 1
	ClientErrorBurst = 5
)

// クライアントの出来事の通知（control の client_event）のレート（件/秒。バーストは 10 件）。
// 接続の理由・ページの表示の変化・自分から切断する理由で、多数は要らない
const (
	ClientEventRate  = 2
	ClientEventBurst = 10
)

// ClientEvents は、クライアントが control の client_event（と、WebSocket を閉じるときの理由）で知らせてよい出来事。
// これ以外は拒否する（クライアントから来る文字列をそのままログに書かない）。
//   - connect_*：この接続を始めた理由（最初の接続・切断の後の自動の再接続・「再接続」のボタン・ページの復帰）
//   - page_*：ページが隠れた・表示に戻った（iPhone のアプリの切り替えなど。接続はそのまま）
//   - close_*：クライアントが自分から切断する理由（「再接続」のボタン・ページの終了・ログアウト・WebRTC の失敗）
var ClientEvents = map[string]bool{
	"connect_initial": true, "connect_retry": true, "connect_reconnect": true, "connect_pageshow": true,
	"page_hidden": true, "page_visible": true,
	"close_reconnect": true, "close_pagehide": true, "close_logout": true, "close_failed": true,
}

// IsCloseEvent は、クライアントが自分から切断する理由（close_*）かどうかを返す。
func IsCloseEvent(ev string) bool { return ClientEvents[ev] && strings.HasPrefix(ev, "close_") }

// Sink はピアからヘルパーへの送り先（gateway/internal/ipc.Link が実装する）。
type Sink interface {
	Send(m ipc.Message) error
	RequestKeyframe()
}

// Hooks はピアの出来事の通知先。どれも nil でよい。
type Hooks struct {
	OnCandidate   func(webrtc.ICECandidateInit)         // ゲートウェイ側の ICE 候補
	OnState       func(webrtc.PeerConnectionState)      // 接続状態の変化
	OnControlOpen func()                                // control チャネルが開いた（初期状態の通知用）
	OnReleaseAll  func(reason string)                   // ヘルパーへ release_all を送った
	OnDTLS        func(remote, offered string, ok bool) // DTLS 確立時のリモート証明書のフィンガープリント
	OnICEState    func(webrtc.ICEConnectionState)       // ICE の接続状態の変化（切断の理由の記録用）
	OnClientEvent func(event string)                    // クライアントの出来事の通知（client_event。ClientEvents のどれか）
	OnCursorOpen  func()                                // cursor チャネルが開いた（最後のカーソルの状態の通知用）
	TextMethod    func() string                         // ヘルパーの今の確定文字列の入れ方（ipc.TextMethod*。分からなければ ""）
}

// SrcKeyField と SrcKeyFieldStart は、キー入力として送る欄（パスワードなど。web/keyinput.js）からのキーの src。
// クライアントは、1 回の送信の最初のキーに SrcKeyFieldStart、残りに SrcKeyField を付ける。
// この経路は、中身・文字数・キーの件数を一切記録しない（パスワードの長さを残さないため。2026-12-18）。
// -debug のログにも書かず、InputCounts には送信の回数（SrcKeyFieldStart の押下の数）だけを数える。
const (
	SrcKeyField      = "keyfield"
	SrcKeyFieldStart = "keyfield.start"
)

func isKeyField(src string) bool { return src == SrcKeyField || src == SrcKeyFieldStart }

// InputCounts は、1 つの接続でヘルパーへ送った入力の経路別の件数（監査ログの切断の行に書く）。
// 入力の中身、1 件ずつの時刻、キーの種類は持たない。
type InputCounts struct {
	Keys              uint64 `json:"keys"`                         // キー入力（押下の回数。キー入力として送る欄の分を除く）
	KeyFieldSends     uint64 `json:"keyfield_sends"`               // キー入力として送る欄（鍵入力）で送信した回数（文字数・キーの件数は数えない）
	TextIBus          uint64 `json:"text_ibus"`                    // 確定文字列（IBus）の件数
	TextIBusChars     uint64 `json:"text_ibus_chars"`              // その文字数の合計
	TextClipboard     uint64 `json:"text_clipboard"`               // 確定文字列（クリップボード）の件数
	TextClipboardChar uint64 `json:"text_clipboard_chars"`         // その文字数の合計
	TextUnknown       uint64 `json:"text_unknown,omitempty"`       // 入れ方の分からない確定文字列の件数（ヘルパーが知らせないとき）
	TextUnknownChars  uint64 `json:"text_unknown_chars,omitempty"` // その文字数の合計
	Buttons           uint64 `json:"buttons"`                      // ポインタのボタンの押下の回数
	Wheels            uint64 `json:"wheels"`                       // ホイールの件数
}

// Stats はピアごとの破棄・異常の統計。
type Stats struct {
	VideoDropped  uint64 `json:"video_dropped"`  // 背圧で捨てた映像フレーム
	MotionDropped uint64 `json:"motion_dropped"` // レート制限で捨てた motion
	InputDropped  uint64 `json:"input_dropped"`  // レート制限で捨てた input
	SeqErrors     uint64 `json:"seq_errors"`     // 通し番号の欠番・逆行で捨てた input
}

// Peer は 1 クライアント分の PeerConnection。
type Peer struct {
	engine *Engine
	pc     *webrtc.PeerConnection
	sink   Sink
	log    *slog.Logger
	hooks  Hooks
	video  *videoQueue

	motionRL *ratelimit.Bucket
	inputRL  *ratelimit.Bucket
	errorRL  *ratelimit.Bucket // client_error の報告
	eventRL  *ratelimit.Bucket // client_event の通知

	mu        sync.Mutex
	channels  map[string]*webrtc.DataChannel
	heldKeys  map[string]bool
	buttons   uint8
	lastSeq   uint64
	seqErrors uint64
	dirty     bool // 最後の release_all 以降にヘルパーへ入力を送ったか
	closed    bool
	offerFP   string
	plid      string // 映像の profile-level-id（answer の fmtp に書く）
	logAt     map[string]time.Time
	counts    InputCounts // ヘルパーへ送った入力の件数（mu で守る）

	// lastInput は、クライアントからの最後の入力（motion・input チャネルの、解釈できたメッセージ）の時刻（UnixNano）。
	// 無操作の切断（server の idle）の判断に使う。レート制限で捨てた入力も、操作があったとみなして数える
	lastInput atomic.Int64
}

// NewPeer は DefaultProfileLevelID で NewPeerH264 を呼ぶ。
func (e *Engine) NewPeer(sink Sink, log *slog.Logger, hooks Hooks) (*Peer, error) {
	return e.NewPeerH264(DefaultProfileLevelID, sink, log, hooks)
}

// NewPeerH264 はピア専用の映像トラックと送信キューを持つ PeerConnection を作る。
// profileLevelID（ProfileLevelID で実際のストリームの SPS から求めたもの）を SDP の H.264 に使う。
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
		channels: map[string]*webrtc.DataChannel{},
		heldKeys: map[string]bool{},
		logAt:    map[string]time.Time{},
		plid:     profileLevelID,
	}
	p.lastInput.Store(time.Now().UnixNano())
	p.video = newVideoQueue(track, sink.RequestKeyframe)
	go p.readRTCP(sender)

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil && hooks.OnCandidate != nil {
			hooks.OnCandidate(c.ToJSON())
		}
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		log.Info("WebRTC 接続状態", "state", s.String())
		if s == webrtc.PeerConnectionStateConnected {
			// 新規ピアはキーフレームが届くまで映像を復号できない
			sink.RequestKeyframe()
			go p.reportDTLS(sender)
		}
		if hooks.OnState != nil {
			hooks.OnState(s)
		}
	})
	pc.OnICEConnectionStateChange(func(s webrtc.ICEConnectionState) {
		log.Info("ICE の接続状態", "state", s.String())
		if hooks.OnICEState != nil {
			hooks.OnICEState(s)
		}
	})
	pc.OnDataChannel(p.acceptDataChannel)
	e.register(p)
	return p, nil
}

var fingerprintRE = regexp.MustCompile(`(?mi)^a=fingerprint:sha-256 ([0-9A-F:]+)\s*$`)

// HandleOffer はクライアントの offer を適用して answer を返す。
// offer は認証済みの /ws からのみ渡されること（DTLS 束縛の前提。docs/ARCHITECTURE.md）。
func (p *Peer) HandleOffer(sdp string) (string, error) {
	if m := fingerprintRE.FindStringSubmatch(sdp); m != nil {
		p.mu.Lock()
		p.offerFP = strings.ToUpper(m[1])
		p.mu.Unlock()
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
	// Pion は加工した SDP を SetLocalDescription で受け付けないため、クライアントへ返す文面だけを書き換える
	// （Pion 側の送信は fmtp の level を使わない）
	return SetAnswerLevel(p.pc.LocalDescription().SDP, p.plid), nil
}

// reportDTLS は確立した DTLS のリモート証明書のフィンガープリントを、offer の a=fingerprint と照合して通知する。
// Pion 自身も照合しており（検証は無効化していない）、ここでの不一致は起こらないはずだが、念のため切断する。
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
		p.log.Error("DTLS のリモート証明書が offer のフィンガープリントと一致しません。切断します")
		p.Close()
	}
}

// Fingerprint は DER 証明書の SHA-256 フィンガープリントを SDP と同じ書式（大文字 16 進のコロン区切り）で返す。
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

// AddCandidate はクライアントの ICE 候補を追加する。
func (p *Peer) AddCandidate(c webrtc.ICECandidateInit) error {
	return p.pc.AddICECandidate(c)
}

// SendControl は control チャネルで JSON をクライアントへ送る（開いていなければ捨てる）。
func (p *Peer) SendControl(v any) { p.sendJSON(LabelControl, v) }

// SendCursor は cursor チャネルで JSON をクライアントへ送る（開いていなければ捨てる）。
func (p *Peer) SendCursor(v any) { p.sendJSON(LabelCursor, v) }

func (p *Peer) sendJSON(label string, v any) {
	p.mu.Lock()
	dc := p.channels[label]
	p.mu.Unlock()
	if dc == nil || dc.ReadyState() != webrtc.DataChannelStateOpen {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	_ = dc.SendText(string(b))
}

// Stats は破棄・異常の統計を返す。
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

// InputCounts は、この接続でヘルパーへ送った入力の経路別の件数を返す。
func (p *Peer) InputCounts() InputCounts {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.counts
}

// LastInput は、クライアントからの最後の入力（ポインタの移動を含む）の時刻を返す。入力がなければピアを作った時刻。
func (p *Peer) LastInput() time.Time { return time.Unix(0, p.lastInput.Load()) }

// Close は押下中の入力を解放（release_all）してから接続を閉じる。
func (p *Peer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()

	p.releaseAll("ピア切断")
	if n := p.errorRL.Dropped(); n > 0 {
		p.log.Info("クライアントの例外の報告をレート制限で捨てました", "count", n)
	}
	p.engine.unregister(p)
	p.video.close()
	_ = p.pc.Close()
}

// releaseAll はヘルパーへ release_all を送る。前回の release_all 以降に入力を送っていなければ何もしない。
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
		p.log.Warn("release_all を送れません", "reason", reason, "err", err)
	}
	p.log.Info("release_all を送信", "reason", reason)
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

// expectedReliability は各ラベルに要求する信頼性設定を確認する。
func expectedReliability(dc *webrtc.DataChannel) error {
	if !dc.Ordered() {
		return errors.New("ordered=false は受理しません")
	}
	if dc.MaxPacketLifeTime() != nil {
		return errors.New("maxPacketLifeTime は受理しません")
	}
	mr := dc.MaxRetransmits()
	switch dc.Label() {
	case LabelMotion, LabelCursor:
		if mr == nil || *mr != 0 {
			return fmt.Errorf("%s は maxRetransmits=0 が必要です", dc.Label())
		}
	case LabelInput, LabelControl:
		if mr != nil {
			return errors.New("信頼性ありのチャネルに maxRetransmits は指定できません")
		}
	default:
		return fmt.Errorf("未知のラベル %q", dc.Label())
	}
	return nil
}

func (p *Peer) acceptDataChannel(dc *webrtc.DataChannel) {
	label := dc.Label()
	if err := expectedReliability(dc); err != nil {
		p.log.Warn("DataChannel を拒否", "label", label, "err", err)
		_ = dc.Close()
		return
	}
	p.mu.Lock()
	if p.channels[label] != nil {
		p.mu.Unlock()
		p.log.Warn("同じラベルの DataChannel が重複したため拒否", "label", label)
		_ = dc.Close()
		return
	}
	p.channels[label] = dc
	p.mu.Unlock()
	// 実機で入力が届かないときの切り分け用に、受理と最初のメッセージを記録する（内容は出さない）
	p.log.Info("DataChannel を受理", "label", label)
	var first sync.Once

	switch label {
	case LabelControl:
		dc.OnOpen(func() {
			if p.hooks.OnControlOpen != nil {
				p.hooks.OnControlOpen()
			}
		})
	case LabelInput:
		// 入力チャネルが閉じたら押しっぱなしを残さない
		dc.OnClose(func() { p.releaseAll("input DataChannel 切断") })
	case LabelCursor:
		dc.OnOpen(func() {
			if p.hooks.OnCursorOpen != nil {
				p.hooks.OnCursorOpen()
			}
		})
	}
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		first.Do(func() { p.log.Info("DataChannel の最初のメッセージを受信", "label", label) })
		if err := p.handle(label, msg); err != nil {
			p.warnThrottled(label, "クライアント入力を破棄", "channel", label, "err", err)
		}
	})
}

// warnThrottled は key ごとに 1 秒に 1 回までログを出す。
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
	if label == LabelCursor {
		return errors.New("cursor チャネルはゲートウェイから送るだけです")
	}
	if !msg.IsString {
		return errors.New("テキストメッセージのみ受理します")
	}
	if len(msg.Data) > maxDCMessage {
		return fmt.Errorf("メッセージが大きすぎます (%d bytes)", len(msg.Data))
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
	if (label == LabelMotion || label == LabelInput) && !isReleaseAll(m) {
		// 無操作の切断の判断用（中身は見ない）。release_all は、ページが隠れたときなどにクライアントが自動で送るので数えない
		p.lastInput.Store(time.Now().UnixNano())
	}
	if meta.Src != "" && !isKeyField(meta.Src) {
		// 文字入力の経路の切り分け用（-debug のときだけ）。入力の内容（キーや文字）は出さない。
		// キー入力として送る欄（パスワードなど）の分は、1 件ずつの時刻が残らないよう書かない
		p.log.Debug("入力の経路", "seq", meta.Seq, "t", inputKind(m), "src", meta.Src)
	}
	switch label {
	case LabelMotion:
		if !p.motionRL.Allow() {
			return nil // 破棄数は Stats に出る
		}
		return p.sendIfOpen(m)
	case LabelControl:
		if c := m.(*ipc.Control); c.Kind == ipc.CtrlKeyframeRequest {
			p.sink.RequestKeyframe()
			return nil
		}
		return p.sendIfOpen(m)
	}
	return p.handleInput(meta.Seq, meta.Src, m)
}

// reportClientError は、クライアントの入力処理で起きた例外の名前を記録する（タップの原因の切り分け用）。
// 名前と場所は ParseClientMessage で英数字だけに限っている。レート制限を超えた分は捨てる
func (p *Peer) reportClientError(ce *ClientError) {
	if !p.errorRL.Allow() {
		return
	}
	p.log.Warn("クライアントの入力処理で例外", "where", ce.Where, "name", ce.Name)
}

// reportClientEvent は、クライアントの出来事（接続の理由・ページの表示・切断の理由）を記録し、通知する。
// 出来事の名前は ParseClientMessage で ClientEvents に限っている。レート制限を超えた分は捨てる
func (p *Peer) reportClientEvent(ev string) {
	if !p.eventRL.Allow() {
		return
	}
	p.log.Info("クライアントの出来事", "event", ev)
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
	closed := p.closed
	p.mu.Unlock()
	if closed {
		return nil
	}
	return p.sink.Send(m)
}

// handleInput は input チャネルのメッセージを通し番号・レート制限・押下状態の順に確認してヘルパーへ送る。
func (p *Peer) handleInput(seq uint64, src string, m ipc.Message) error {
	if c, ok := m.(*ipc.Control); ok && c.Kind == ipc.CtrlReleaseAll {
		if err := p.checkSeq(seq); err != nil {
			return err
		}
		p.mu.Lock()
		p.dirty = true // クライアントからの明示要求は常に送る
		p.mu.Unlock()
		p.releaseAll("クライアント要求")
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	if err := p.checkSeqLocked(seq); err != nil {
		return err
	}
	// 押下中のキー・ボタンの解放はレート制限の対象外（捨てると押しっぱなしになるため。数は押下中のものに限られる）
	if !p.isRelease(m) && !p.inputRL.Allow() {
		return nil
	}
	prevButtons := p.buttons
	switch v := m.(type) {
	case *ipc.Key:
		if v.Down {
			if !p.heldKeys[v.Code] && len(p.heldKeys) >= maxHeldKeys {
				return errors.New("同時押下キーが多すぎます")
			}
			p.heldKeys[v.Code] = true
		} else {
			delete(p.heldKeys, v.Code)
		}
	case *ipc.Button:
		p.buttons = v.Buttons
	}
	p.dirty = true
	// Send は IPC 書き込み（最大 2 秒）を伴うが、input の順序を保つためロックを持ったまま送る
	if err := p.sink.Send(m); err != nil {
		return err
	}
	p.count(src, m, prevButtons)
	return nil
}

// count は、ヘルパーへ送った入力を経路別に数える（mu を持って呼ぶ）。中身は数えるだけで残さない。
func (p *Peer) count(src string, m ipc.Message, prevButtons uint8) {
	c := &p.counts
	switch v := m.(type) {
	case *ipc.Key:
		if isKeyField(src) {
			// 鍵入力は送信の回数だけ（最初のキーの押下）。キーの件数と文字数は数えない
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

// checkSeqLocked は通し番号が直前 +1 であることを確認する。
// 逆行・重複は破棄（基準は変えない）。欠番は破棄したうえで基準をその番号に進める（以降のメッセージは通す）。
func (p *Peer) checkSeqLocked(seq uint64) error {
	switch {
	case seq == p.lastSeq+1:
		p.lastSeq = seq
		return nil
	case seq <= p.lastSeq:
		p.seqErrors++
		p.log.Warn("input の通し番号が逆行しました。破棄します", "expected", p.lastSeq+1, "got", seq)
		return errSeq
	default:
		p.seqErrors++
		p.log.Warn("input の通し番号に欠番があります。破棄します", "expected", p.lastSeq+1, "got", seq)
		p.lastSeq = seq
		return errSeq
	}
}

var errSeq = errors.New("通し番号の異常")

// ---- クライアントからのメッセージ（JSON） ----

type motionMsg struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
}

type inputMsg struct {
	Seq  *uint64  `json:"seq"`
	Src  string   `json:"src"` // どのイベントから送ったか（keydown、beforeinput.insertText、compositionend など）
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
}

type controlMsg struct {
	Type   string `json:"type"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	FPS    int    `json:"fps"`
	Where  string `json:"where"`  // client_error：例外が起きた処理（setPointerCapture など）
	Name   string `json:"name"`   // client_error：例外の名前（NotFoundError など）
	Method string `json:"method"` // set_text_method：確定文字列の入れ方（ibus / clipboard）
	Event  string `json:"event"`  // client_event：出来事（ClientEvents のどれか）
	Mode   string `json:"mode"`   // set_cursor_mode：カーソルの描き方（client / embedded）
}

// Meta は、クライアントのメッセージのうち IPC に載せない情報。
type Meta struct {
	Seq         uint64       // input の通し番号（IPC 上の番号は Conn.Send が振り直す）
	Src         string       // input をどのイベントから送ったか（任意。-debug のときだけログに出す）
	ClientError *ClientError // control の client_error（このとき IPC メッセージは nil）
	ClientEvent string       // control の client_event（このとき IPC メッセージは nil）
}

// ClientError は、クライアントの入力処理で起きた例外の報告。
type ClientError struct {
	Where, Name string
}

// 例外の報告と入力の経路に使える文字列。クライアントから来る文字列をそのままログに書かないよう、英数字に限る
var (
	errorNameRE  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,47}$`)
	errorWhereRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,31}$`)
	srcRE        = regexp.MustCompile(`^[a-z][A-Za-z]{0,23}(\.[a-z][A-Za-z]{0,39})?$`)
)

func unit(v *float64) (float32, error) {
	if v == nil {
		return 0, errors.New("x, y は必須です")
	}
	if *v < 0 || *v > 1 {
		return 0, fmt.Errorf("座標が範囲外です (%v)", *v)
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

// ParseClientMessage はクライアントの DataChannel メッセージを検証して IPC メッセージに変換する。
// input チャネルでは通し番号と経路も Meta で返す。
// input の release_all は ipc.Control{Kind: release_all} として返す。
// control の client_error は IPC に載せないので、メッセージは nil で Meta.ClientError に入れて返す。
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
			return nil, Meta{}, errors.New("seq（1 以上）は必須です")
		}
		if v.Src != "" && !srcRE.MatchString(v.Src) {
			return nil, Meta{}, errors.New("src の書式が不正です")
		}
		meta.Seq, meta.Src = *v.Seq, v.Src
		var err error
		if m, err = parseInput(&v, meta.Seq); err != nil {
			return nil, Meta{}, err
		}
	case LabelControl:
		var v controlMsg
		if err := strictUnmarshal(data, &v); err != nil {
			return nil, Meta{}, err
		}
		switch v.Type {
		case "client_event":
			if v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Method != "" || v.Where != "" || v.Name != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("client_event に関係のないフィールドがあります")
			}
			if !ClientEvents[v.Event] {
				return nil, Meta{}, errors.New("client_event の event が未知です")
			}
			return nil, Meta{ClientEvent: v.Event}, nil
		case "client_error":
			if v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Method != "" || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("client_error に関係のないフィールドがあります")
			}
			if !errorWhereRE.MatchString(v.Where) || !errorNameRE.MatchString(v.Name) {
				return nil, Meta{}, errors.New("client_error の where / name は英数字に限ります")
			}
			return nil, Meta{ClientError: &ClientError{Where: v.Where, Name: v.Name}}, nil
		case ipc.CtrlSetTextMethod:
			if v.Where != "" || v.Name != "" || v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, errors.New("set_text_method に関係のないフィールドがあります")
			}
			m = &ipc.Control{Kind: v.Type, Method: v.Method}
		case ipc.CtrlSetCursorMode:
			if v.Where != "" || v.Name != "" || v.Width != 0 || v.Height != 0 || v.FPS != 0 || v.Event != "" || v.Method != "" {
				return nil, Meta{}, errors.New("set_cursor_mode に関係のないフィールドがあります")
			}
			m = &ipc.Control{Kind: v.Type, Mode: v.Mode}
		case ipc.CtrlKeyframeRequest, ipc.CtrlSetVideo:
			if v.Where != "" || v.Name != "" || v.Method != "" || v.Event != "" || v.Mode != "" {
				return nil, Meta{}, fmt.Errorf("%s に関係のないフィールドがあります", v.Type)
			}
			m = &ipc.Control{Kind: v.Type, Width: v.Width, Height: v.Height, FPS: v.FPS}
		default:
			return nil, Meta{}, fmt.Errorf("クライアントから送れない制御種別 %q", v.Type)
		}
	default:
		return nil, Meta{}, fmt.Errorf("未知のチャネル %q", label)
	}
	if err := m.Validate(); err != nil {
		return nil, Meta{}, err
	}
	return m, meta, nil
}

// parseInput は input メッセージを種別ごとに変換する。種別に関係のないフィールドがあれば拒否する。
func parseInput(v *inputMsg, seq uint64) (ipc.Message, error) {
	hasXY := v.X != nil || v.Y != nil
	hasKey := v.Code != "" || v.Down != nil || v.Mods != 0
	hasWheel := v.DX != 0 || v.DY != 0
	extra := func(bad bool) error {
		if bad {
			return fmt.Errorf("%s に関係のないフィールドがあります", v.T)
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
			return nil, errors.New("b は必須です")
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
			return nil, errors.New("down は必須です")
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
	return nil, fmt.Errorf("未知の input 種別 %q", v.T)
}

func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("JSON を解釈できません: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("JSON の後ろに余分なデータがあります")
	}
	return nil
}
