package ipc

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// Conn は HELLO 交換済みの IPC 接続。送受信の向き（役割ごとに許される type）を強制する。
type Conn struct {
	nc     net.Conn
	rd     *Reader
	wmu    sync.Mutex
	local  Hello
	remote Hello

	sendSeq uint64 // wmu で保護。最後に送った入力系メッセージの通し番号
	recvSeq uint64 // Recv は単一ゴルーチンから呼ぶ前提
}

// Handshake は local の HELLO を送り、相手の HELLO を受け取って検証する。
// 相手のバージョン不一致・役割の不整合・最初のメッセージが HELLO でない場合はエラー（呼び出し側が切断する）。
func Handshake(nc net.Conn, local Hello, timeout time.Duration) (*Conn, error) {
	local.Version = ProtocolVersion
	if err := local.Validate(); err != nil {
		return nil, err
	}
	c := &Conn{nc: nc, rd: NewReader(nc), local: local}
	if timeout > 0 {
		_ = nc.SetDeadline(time.Now().Add(timeout))
		defer nc.SetDeadline(time.Time{})
	}

	// 双方が同時に HELLO を送るため、同期的なパイプでも詰まらないよう送信を並行させる
	werr := make(chan error, 1)
	go func() { werr <- c.write(&local) }()

	m, err := c.rd.ReadMessage()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrHandshake, err)
	}
	if err := <-werr; err != nil {
		return nil, fmt.Errorf("%w: HELLO 送信: %v", ErrHandshake, err)
	}
	h, ok := m.(*Hello)
	if !ok {
		return nil, fmt.Errorf("%w: 最初のメッセージが HELLO ではありません (%s)", ErrHandshake, m.Type())
	}
	if h.Version != ProtocolVersion {
		return nil, fmt.Errorf("%w: プロトコルバージョン不一致 (相手 %d, 自分 %d)", ErrHandshake, h.Version, ProtocolVersion)
	}
	if h.Role == local.Role {
		return nil, fmt.Errorf("%w: 相手の役割が自分と同じです (%s)", ErrHandshake, h.Role)
	}
	c.remote = *h
	return c, nil
}

// Local は自分が送った HELLO を返す。
func (c *Conn) Local() Hello { return c.local }

// Remote は相手から受け取った HELLO を返す。
func (c *Conn) Remote() Hello { return c.remote }

// Send は m を送る。自分の役割で送れない種別ならエラー。複数ゴルーチンから呼んでよい。
// 入力系メッセージ（Sequenced）には、書き込む順に接続ごとの通し番号（1 から）を振る。
// m の通し番号フィールドは上書きされる。
func (c *Conn) Send(m Message) error {
	if err := allowed(c.local.Role, m); err != nil {
		return err
	}
	return c.write(m)
}

func (c *Conn) write(m Message) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	sq, isSeq := m.(Sequenced)
	if isSeq {
		sq.setSeq(c.sendSeq + 1)
	}
	b, err := Encode(m)
	if err != nil {
		return err
	}
	// 相手が詰まっても送信側を無期限に止めない
	_ = c.nc.SetWriteDeadline(time.Now().Add(WriteTimeout))
	if _, err = c.nc.Write(b); err != nil {
		// 途中まで書いたフレームでストリームが壊れているので接続ごと閉じる
		c.nc.Close()
		return err
	}
	if isSeq {
		c.sendSeq++
	}
	return nil
}

// WriteTimeout は 1 フレームの書き込みにかけてよい最大時間。超えたら書き込みエラーになる。
const WriteTimeout = 2 * time.Second

// Recv は次のメッセージを受け取る。相手の役割で送れない種別や 2 回目の HELLO はエラー。
// 入力系メッセージの通し番号が直前 +1 でなければ（欠番・逆行・重複）ErrSequence。
// エラーが返ったら接続を閉じること（一切の不正を受理しない）。単一ゴルーチンから呼ぶこと。
func (c *Conn) Recv() (Message, error) {
	m, err := c.rd.ReadMessage()
	if err != nil {
		return nil, err
	}
	if err := allowed(c.remote.Role, m); err != nil {
		return nil, err
	}
	if sq, ok := m.(Sequenced); ok {
		if sq.SeqNo() != c.recvSeq+1 {
			return nil, fmt.Errorf("%w (%s: 期待 %d, 受信 %d)", ErrSequence, m.Type(), c.recvSeq+1, sq.SeqNo())
		}
		c.recvSeq++
	}
	return m, nil
}

// Close は接続を閉じる。
func (c *Conn) Close() error { return c.nc.Close() }

// allowed は role の送信者が m を送ってよいかを返す。
func allowed(role string, m Message) error {
	t := m.Type()
	if t == TypeHello {
		return fmt.Errorf("%w: HELLO は接続直後の 1 回のみです", ErrWrongDirection)
	}
	ok := false
	switch role {
	case RoleHelper:
		switch v := m.(type) {
		case *VideoFrame, *CursorShape, *CursorState:
			ok = true
		case *Control:
			ok = v.Kind == CtrlVideoInfo || v.Kind == CtrlInputEcho || v.Kind == CtrlTextMethod || v.Kind == CtrlScrollPref ||
				v.Kind == CtrlCursorMode || v.Kind == CtrlIMEReverted
		}
	case RoleGateway:
		switch v := m.(type) {
		case *Motion, *Button, *Wheel, *Key, *Text:
			ok = true
		case *Control:
			ok = v.Kind == CtrlKeyframeRequest || v.Kind == CtrlSetVideo || v.Kind == CtrlReleaseAll ||
				v.Kind == CtrlCaptureStart || v.Kind == CtrlCaptureStop || v.Kind == CtrlSetTextMethod ||
				v.Kind == CtrlSetCursorMode
		}
	}
	if !ok {
		detail := t.String()
		if c, isCtrl := m.(*Control); isCtrl {
			detail += "/" + c.Kind
		}
		return fmt.Errorf("%w: %s は %s から送れません", ErrWrongDirection, detail, role)
	}
	return nil
}

// IsClosed は err が接続終了を表すかを返す（ログを静かにするため）。
func IsClosed(err error) bool {
	return errors.Is(err, net.ErrClosed)
}
