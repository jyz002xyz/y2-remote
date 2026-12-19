// Package admin は起動中のゲートウェイの管理用 Unix ソケット（登録トークンの発行）を扱う。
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
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// Request は CLI からの要求（1 行の JSON）。
type Request struct {
	Cmd   string `json:"cmd"` // "enroll"
	Admin bool   `json:"admin"`
	Label string `json:"label"`
}

// Response はゲートウェイからの応答（1 行の JSON）。
type Response struct {
	Error   string    `json:"error,omitempty"`
	Token   string    `json:"token,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	URLs    []string  `json:"urls,omitempty"`
	RPID    string    `json:"rp_id,omitempty"`
	Admin   bool      `json:"admin,omitempty"`
	Label   string    `json:"label,omitempty"`
}

// EnrollFunc は登録トークンを発行する。
type EnrollFunc func(admin bool, label string) (Response, error)

const (
	maxRequest = 4 << 10
	ioTimeout  = 5 * time.Second
)

// Server は管理用ソケットの待ち受け。
type Server struct {
	l      *net.UnixListener
	enroll EnrollFunc
	log    *slog.Logger
}

// Listen は path で待ち受ける（ディレクトリ 0700、ソケット 0600。応答しない古いソケットは消す）。
func Listen(path string, enroll EnrollFunc, log *slog.Logger) (*Server, error) {
	l, err := ipc.Listen(path)
	if err != nil {
		return nil, fmt.Errorf("管理用ソケット: %w", err)
	}
	return &Server{l: l, enroll: enroll, log: log}, nil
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
		switch req.Cmd {
		case "enroll":
			r, err := s.enroll(req.Admin, req.Label)
			if err != nil {
				return Response{Error: err.Error()}
			}
			s.log.Info("登録トークンを発行しました（管理用ソケット）", "admin", req.Admin, "label", req.Label, "expires", r.Expires.Format(time.TimeOnly))
			return r
		}
		return Response{Error: fmt.Sprintf("未知のコマンド %q", req.Cmd)}
	}()
	b, _ := json.Marshal(resp)
	_, _ = c.Write(append(b, '\n'))
}

// Enroll は CLI 側から管理用ソケットに登録トークンの発行を求める。
func Enroll(path string, isAdmin bool, label string) (Response, error) {
	c, err := ipc.Dial(path)
	if err != nil {
		return Response{}, fmt.Errorf("ゲートウェイの管理用ソケット %s に接続できません（ゲートウェイは起動していますか）: %w", path, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(ioTimeout))
	b, _ := json.Marshal(Request{Cmd: "enroll", Admin: isAdmin, Label: label})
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
