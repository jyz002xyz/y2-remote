// Package admin は起動中のゲートウェイの管理用 Unix ソケット（登録トークンの発行と、設定の読み書き。docs/SETTINGS.md）を扱う。
// ソケットは $XDG_RUNTIME_DIR/y2-remote/admin.sock（0600、ディレクトリ 0700）。
// 双方が相手プロセスの UID を確認する（y2-remote/ipc と同じ仕組み）。SSH 経由でも同じユーザーなら使える。
package admin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Request は CLI・GUI からの要求（1 行の JSON）。docs/SETTINGS.md の 3 章。
type Request struct {
	Cmd   string `json:"cmd"` // enroll・status・config_get・config_validate・config_set・config_confirm・config_revert
	Admin bool   `json:"admin,omitempty"`
	Label string `json:"label,omitempty"`
	// By は監査ログに残す呼び出し元の名前（y2-remotectl・y2-remote-settings）
	By        string   `json:"by,omitempty"`
	Changes   []Change `json:"changes,omitempty"`
	RestartOK bool     `json:"restart_ok,omitempty"`
}

// Change は設定の 1 項目の変更。Reset なら既定（下の層の値）に戻す。並びの項目はカンマ区切り。
type Change struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Reset bool   `json:"reset,omitempty"`
}

// Response はゲートウェイからの応答（1 行の JSON）。
type Response struct {
	Error   string    `json:"error,omitempty"`
	Code    string    `json:"code,omitempty"` // 誤りの種類（invalid・restart_required・busy・no_trial・not_writable・locked）
	Token   string    `json:"token,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	URLs    []string  `json:"urls,omitempty"`
	RPID    string    `json:"rp_id,omitempty"`
	Admin   bool      `json:"admin,omitempty"`
	Label   string    `json:"label,omitempty"`

	Status *Status `json:"status,omitempty"`
	Items  []Item  `json:"items,omitempty"`
	Result *Result `json:"result,omitempty"`

	// After は応答を書き終えてから呼ぶ処理（再起動など）。送らない
	After func() `json:"-"`
}

// Item は設定の 1 項目（config_get）。
type Item struct {
	Key     string   `json:"key"`
	Kind    string   `json:"kind"` // server・client
	Type    string   `json:"type"` // addr・ip・port・dns・string・list・path・duration・bool・enum
	Value   string   `json:"value"`
	Default string   `json:"default"`
	Source  string   `json:"source"` // default・system・user・file・command-line
	Restart bool     `json:"restart"`
	Locked  bool     `json:"locked"`
	Choices []string `json:"choices,omitempty"`
	Min     string   `json:"min,omitempty"`
	Max     string   `json:"max,omitempty"`
	Label   string   `json:"label"` // 表示名（日本語）
}

// Result は検証・変更の結果（config_validate・config_set）。
type Result struct {
	OK           bool          `json:"ok"`
	Errors       []FieldError  `json:"errors,omitempty"`
	Warnings     []string      `json:"warnings,omitempty"`
	Restart      bool          `json:"restart"`
	Changes      []ValueChange `json:"changes,omitempty"`
	Applied      bool          `json:"applied,omitempty"`
	TrialSeconds int           `json:"trial_seconds,omitempty"`
}

// FieldError は項目ごとの誤り（Key が空なら項目をまたぐ誤り）。
type FieldError struct {
	Key     string `json:"key,omitempty"`
	Message string `json:"message"`
}

// ValueChange は変更前後の値。
type ValueChange struct {
	Key string `json:"key"`
	Old string `json:"old"`
	New string `json:"new"`
}

// Status はゲートウェイの状態（status）。
type Status struct {
	Version     string    `json:"version"`
	PID         int       `json:"pid"`
	Started     time.Time `json:"started"`
	URLs        []string  `json:"urls"`
	Clients     int       `json:"clients"`
	Helper      bool      `json:"helper"`
	ConfigFile  string    `json:"config_file,omitempty"`
	Writable    bool      `json:"writable"`
	Trial       *Trial    `json:"trial,omitempty"`
	Last        *Last     `json:"last,omitempty"`
	TrialPeriod int       `json:"trial_period_s"`
}

// Trial は確定待ちの状態。
type Trial struct {
	Phase       string        `json:"phase"` // applying・trial
	Deadline    time.Time     `json:"deadline,omitzero"`
	RemainingMS int64         `json:"remaining_ms"`
	Changes     []ValueChange `json:"changes"`
}

// Last は最後の確定・取り消しの結果。
type Last struct {
	Result string    `json:"result"` // confirmed・reverted
	Reason string    `json:"reason,omitempty"`
	By     string    `json:"by,omitempty"`
	Error  string    `json:"error,omitempty"`
	At     time.Time `json:"at"`
}

// EnrollFunc は登録トークンを発行する。
type EnrollFunc func(admin bool, label string) (Response, error)

// HandlerFunc は enroll 以外の要求を処理する（設定。gateway/internal/settings）。nil なら未知のコマンドとして断る。
type HandlerFunc func(req Request) Response

const (
	maxRequest = 4 << 10
	ioTimeout  = 5 * time.Second
)

// Server は管理用ソケットの待ち受け。
type Server struct {
	l      *net.UnixListener
	enroll EnrollFunc
	log    *slog.Logger

	mu    sync.Mutex
	other HandlerFunc
}

// Listen は path で待ち受ける（ディレクトリ 0700、ソケット 0600。応答しない古いソケットは消す）。
func Listen(path string, enroll EnrollFunc, log *slog.Logger) (*Server, error) {
	l, err := ipc.Listen(path)
	if err != nil {
		return nil, fmt.Errorf("管理用ソケット: %w", err)
	}
	return &Server{l: l, enroll: enroll, log: log}, nil
}

// SetHandler は enroll 以外の要求の処理を設定する。
func (s *Server) SetHandler(h HandlerFunc) {
	s.mu.Lock()
	s.other = h
	s.mu.Unlock()
}

// Serve は ctx が終わるまで要求を処理する。
func (s *Server) Serve(ctx context.Context) {
	stop := context.AfterFunc(ctx, func() { s.l.Close() })
	defer stop()
	for {
		c, err := ipc.AcceptChecked(s.l)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			s.log.Warn("管理用ソケットへの接続を拒否しました", "err", err)
			continue
		}
		go s.handle(c)
	}
}

// Close は待ち受けを閉じる。
func (s *Server) Close() error { return s.l.Close() }

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	var req Request
	resp := func() Response {
		line, err := bufio.NewReader(&limited{r: c, n: maxRequest}).ReadBytes('\n')
		if err != nil {
			return Response{Error: "要求を読めません"}
		}
		if err := strictUnmarshal(line, &req); err != nil {
			return Response{Error: "要求を解釈できません"}
		}
		if req.By != "" && !validBy(req.By) {
			return Response{Error: "by は英小文字・数字・- の 32 文字までにしてください", Code: "invalid"}
		}
		if req.Cmd == "enroll" {
			r, err := s.enroll(req.Admin, req.Label)
			if err != nil {
				return Response{Error: err.Error()}
			}
			s.log.Info("登録トークンを発行しました（管理用ソケット）", "admin", req.Admin, "label", req.Label, "expires", r.Expires.Format(time.TimeOnly))
			return r
		}
		s.mu.Lock()
		h := s.other
		s.mu.Unlock()
		if h != nil {
			return h(req)
		}
		return Response{Error: fmt.Sprintf("未知のコマンド %q", req.Cmd)}
	}()
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
	if resp.After != nil {
		c.Close()
		resp.After()
	}
}

func validBy(s string) bool {
	if len(s) > 32 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// Enroll は CLI 側から管理用ソケットに登録トークンの発行を求める。
func Enroll(path string, isAdmin bool, label string) (Response, error) {
	return Call(path, Request{Cmd: "enroll", Admin: isAdmin, Label: label})
}

// ErrUnavailable は、管理用ソケットに接続できない（ゲートウェイが動いていない）ことを表す。
var ErrUnavailable = errors.New("ゲートウェイに接続できません")

// Call は管理用ソケットに要求を送り、応答を返す。応答に Error があれば、その文の誤りも返す（応答も返す）。
func Call(path string, req Request) (Response, error) {
	c, err := ipc.Dial(path)
	if err != nil {
		return Response{}, fmt.Errorf("%w（管理用ソケット %s。ゲートウェイは起動していますか）: %v", ErrUnavailable, path, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	b, _ := json.Marshal(req)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return Response{}, err
	}
	line, err := bufio.NewReader(&limited{r: c, n: 64 << 10}).ReadBytes('\n')
	if err != nil {
		return Response{}, fmt.Errorf("応答を読めません: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, err
	}
	if resp.Error != "" {
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}

type limited struct {
	r io.Reader
	n int
}

func (l *limited) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, errors.New("要求が大きすぎます")
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.r.Read(p)
	l.n -= n
	return n, err
}

func strictUnmarshal(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("余分なデータがあります")
	}
	return nil
}
