// Package ipc はゲートウェイ側のヘルパー接続（再接続・HELLO 保持・キーフレーム要求の間引き）を管理する。
// コーデック本体は共有モジュール github.com/jyz002xyz/y2-remote/ipc にある。
package ipc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

// keyframeInterval はキーフレーム要求の最短間隔。PLI の連打でエンコーダを止めないため。
const keyframeInterval = 500 * time.Millisecond

// Status はヘルパーの接続状態。
type Status struct {
	Connected bool
	Hello     proto.Hello
}

// Handlers はヘルパーから届いたものの受け取り先。どれも Link の受信ゴルーチンから順に呼ばれる。
type Handlers struct {
	OnVideo   func(*proto.VideoFrame)
	OnControl func(*proto.Control)
	OnStatus  func(Status)
	// カーソルの形と状態（cursor_metadata のヘルパーだけが送る。2026-12-15 追加）
	OnCursorShape func(*proto.CursorShape)
	OnCursorState func(*proto.CursorState)
}

// Link はヘルパーへの接続を維持する。
type Link struct {
	path string
	h    Handlers
	log  *slog.Logger

	mu          sync.Mutex
	conn        *proto.Conn
	lastKFReq   time.Time
	pendingKF   bool
	statusCache Status

	// stopping はゲートウェイの停止処理が始まったことを示す。停止中のヘルパーの切断は異常として扱わない
	stopping atomic.Bool

	// 画面の取得（capture_on_demand のヘルパーのみ）。wantCapture はゲートウェイの希望（クライアントがいるか）、
	// sentCapture は現在の接続に最後に送った状態
	wantCapture bool
	sentCapture bool
}

// SetCapture は画面の取得の希望（クライアントがいるか）を設定する。ヘルパーが capture_on_demand を宣言していれば、
// 状態が変わったときに capture_start / capture_stop を送る。ヘルパーの再接続時には、希望が true なら capture_start を送り直す。
func (l *Link) SetCapture(want bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.wantCapture = want
	l.mu.Unlock()
	l.syncCapture()
}

// syncCapture は現在の接続に送った状態を希望に合わせる。
func (l *Link) syncCapture() {
	l.mu.Lock()
	c := l.conn
	if c == nil || !c.Remote().Has(proto.CapCaptureOnDemand) || l.sentCapture == l.wantCapture {
		l.mu.Unlock()
		return
	}
	want := l.wantCapture
	l.sentCapture = want
	kind := proto.CtrlCaptureStop
	if want {
		kind = proto.CtrlCaptureStart
	}
	// 送信は mu を持ったまま行い、start と stop の順序が入れ替わらないようにする（Send は書き込みの期限つき）
	err := c.Send(&proto.Control{Kind: kind})
	l.mu.Unlock()
	if err != nil {
		l.log.Warn("画面の取得の開始・停止を送れません", "type", kind, "err", err)
		return
	}
	l.log.Info("ヘルパーに画面の取得の"+map[bool]string{true: "開始", false: "停止"}[want]+"を求めました", "type", kind)
}

// NewLink は path のヘルパーへ接続する Link を作る。Run で接続を開始する。
func NewLink(path string, h Handlers, log *slog.Logger) *Link {
	return &Link{path: path, h: h, log: log}
}

// BeginShutdown はゲートウェイの停止処理が始まったことを Link に知らせる。
// これ以降のヘルパーの切断（ヘルパーが先に終わった場合の接続のリセットなど）は、ERROR ではなく INFO で記録する。
// 受け手が nil（ヘルパー接続を持たないテスト用のサーバー）でも何もしない。
func (l *Link) BeginShutdown() {
	if l == nil {
		return
	}
	l.stopping.Store(true)
}

// Status は現在のヘルパー状態を返す。
func (l *Link) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.statusCache
}

// Run は ctx が終わるまで接続と再接続を繰り返す。
func (l *Link) Run(ctx context.Context) {
	backoff := 200 * time.Millisecond
	warned := false
	for ctx.Err() == nil {
		nc, err := proto.Dial(l.path)
		if err != nil {
			if !warned {
				l.log.Info("ヘルパーに接続できません。再試行します", "socket", l.path, "err", err)
				warned = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < 2*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff, warned = 200*time.Millisecond, false

		c, err := proto.Handshake(nc, proto.Hello{Role: proto.RoleGateway, Capabilities: []string{}}, 3*time.Second)
		if err != nil {
			l.log.Error("ヘルパーとのハンドシェイクに失敗。切断します", "err", err)
			nc.Close()
			time.Sleep(time.Second)
			continue
		}
		l.serve(ctx, c)
	}
}

func (l *Link) serve(ctx context.Context, c *proto.Conn) {
	remote := c.Remote()
	l.log.Info("ヘルパーに接続しました", "platform", remote.Platform, "capabilities", remote.Capabilities)
	l.mu.Lock()
	l.conn = c
	l.sentCapture = false
	l.statusCache = Status{Connected: true, Hello: remote}
	l.mu.Unlock()
	l.notify()
	l.syncCapture()

	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

recv:
	for {
		m, err := c.Recv()
		if err != nil {
			switch {
			case ctx.Err() != nil || l.stopping.Load():
				l.log.Info("ゲートウェイの停止中にヘルパーとの接続が終了しました", "err", err)
			case errors.Is(err, io.EOF) || proto.IsClosed(err):
				l.log.Info("ヘルパーとの接続が終了しました")
			default:
				l.log.Error("ヘルパーから不正なメッセージ。切断します", "err", err)
			}
			break recv
		}
		switch v := m.(type) {
		case *proto.VideoFrame:
			if l.h.OnVideo != nil {
				l.h.OnVideo(v)
			}
		case *proto.Control:
			if l.h.OnControl != nil {
				l.h.OnControl(v)
			}
		case *proto.CursorShape:
			if l.h.OnCursorShape != nil {
				l.h.OnCursorShape(v)
			}
		case *proto.CursorState:
			if l.h.OnCursorState != nil {
				l.h.OnCursorState(v)
			}
		}
	}

	c.Close()
	l.mu.Lock()
	l.conn = nil
	l.statusCache = Status{}
	l.mu.Unlock()
	l.notify()
}

func (l *Link) notify() {
	if l.h.OnStatus != nil {
		l.h.OnStatus(l.Status())
	}
}

// ErrNotConnected はヘルパー未接続時の送信エラー。
var ErrNotConnected = errors.New("ヘルパーに接続していません")

// ErrNoTextInput は text_input capability を持たないヘルパーへ TEXT を送ろうとしたときのエラー。
var ErrNoTextInput = errors.New("ヘルパーが text_input に対応していません")

var ErrNoTextMethodSelect = errors.New("ヘルパーが text_method_select に対応していません")

var ErrNoCursorMetadata = errors.New("ヘルパーが cursor_metadata に対応していません")

// Send はヘルパーへメッセージを送る。
func (l *Link) Send(m proto.Message) error {
	l.mu.Lock()
	c := l.conn
	l.mu.Unlock()
	if c == nil {
		return ErrNotConnected
	}
	if _, isText := m.(*proto.Text); isText && !c.Remote().Has(proto.CapTextInput) {
		return ErrNoTextInput
	}
	if ctl, ok := m.(*proto.Control); ok && ctl.Kind == proto.CtrlSetTextMethod && !c.Remote().Has(proto.CapTextMethodSelect) {
		return ErrNoTextMethodSelect
	}
	if ctl, ok := m.(*proto.Control); ok && ctl.Kind == proto.CtrlSetCursorMode && !c.Remote().Has(proto.CapCursorMetadata) {
		return ErrNoCursorMetadata
	}
	return c.Send(m)
}

// RequestKeyframe はキーフレーム要求を送る。短時間の連続要求は 1 回にまとめる。
func (l *Link) RequestKeyframe() {
	l.mu.Lock()
	wait := keyframeInterval - time.Since(l.lastKFReq)
	if wait > 0 {
		if !l.pendingKF {
			l.pendingKF = true
			time.AfterFunc(wait, func() {
				l.mu.Lock()
				l.pendingKF = false
				l.mu.Unlock()
				l.RequestKeyframe()
			})
		}
		l.mu.Unlock()
		return
	}
	l.lastKFReq = time.Now()
	c := l.conn
	l.mu.Unlock()
	if c != nil {
		if err := c.Send(&proto.Control{Kind: proto.CtrlKeyframeRequest}); err != nil {
			l.log.Warn("キーフレーム要求の送信に失敗", "err", err)
		}
	}
}
