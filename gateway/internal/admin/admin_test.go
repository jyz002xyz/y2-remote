package admin

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnrollOverSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rt", "y2-remote")
	path := filepath.Join(dir, "admin.sock")
	var gotAdmin bool
	var gotLabel string
	srv, err := Listen(path, func(a bool, l string) (Response, error) {
		gotAdmin, gotLabel = a, l
		if l == "bad" {
			return Response{}, errors.New("ラベルが不正です")
		}
		return Response{Token: "tok", Expires: time.Now().Add(10 * time.Minute), URLs: []string{"http://localhost:8443/enroll#token=tok"}, RPID: "localhost", Admin: a, Label: l}, nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	// ソケット 0600、ディレクトリ 0700
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o600 {
		t.Fatalf("ソケットのモード %v", fi.Mode())
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("ディレクトリのモード %v", di.Mode())
	}

	r, err := Enroll(path, true, "security-key")
	if err != nil {
		t.Fatal(err)
	}
	if !gotAdmin || gotLabel != "security-key" || r.Token != "tok" || len(r.URLs) != 1 || !r.Admin {
		t.Fatalf("応答 %+v（admin=%v label=%q）", r, gotAdmin, gotLabel)
	}
	if _, err := Enroll(path, false, "bad"); err == nil {
		t.Fatal("ゲートウェイ側のエラーが伝わっていません")
	}

	// 2 つ目の待ち受けは拒否される（ゲートウェイの二重起動）
	if _, err := Listen(path, nil, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("同じパスで 2 つ目の待ち受けができてしまいました")
	}
}

// 不正な要求には応答でエラーを返し、待ち受けは続く
func TestBadRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	srv, err := Listen(path, func(bool, string) (Response, error) { return Response{Token: "t"}, nil }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)
	for _, req := range []string{"not json\n", `{"cmd":"shutdown"}` + "\n", `{"cmd":"enroll","x":1}` + "\n"} {
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte(req))
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		c.Close()
		if n == 0 || !strings.Contains(string(buf[:n]), `"error"`) {
			t.Errorf("%q: 応答 %q", req, buf[:n])
		}
	}
	if r, err := Enroll(path, false, ""); err != nil || r.Token != "t" {
		t.Fatalf("不正な要求の後も使えるはず: %v", err)
	}
}

func TestEnrollWithoutGateway(t *testing.T) {
	if _, err := Enroll(filepath.Join(t.TempDir(), "none.sock"), false, ""); err == nil {
		t.Fatal("ゲートウェイがなければエラーのはず")
	}
}

func TestSettingsHandlerOverSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	srv, err := Listen(path, func(bool, string) (Response, error) { return Response{}, nil }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	after := make(chan struct{}, 1)
	var got Request
	srv.SetHandler(func(req Request) Response {
		got = req
		if req.Cmd == "config_set" {
			return Response{Result: &Result{OK: true, Restart: true}, After: func() { after <- struct{}{} }}
		}
		return Response{Code: "invalid", Error: "未知"}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	resp, err := Call(path, Request{Cmd: "config_set", By: "y2-remotectl", RestartOK: true, Changes: []Change{{Key: "ice-port", Value: "18444"}, {Key: "idle-warn", Reset: true}}})
	if err != nil || resp.Result == nil || !resp.Result.Restart {
		t.Fatalf("応答 %+v %v", resp, err)
	}
	if got.By != "y2-remotectl" || !got.RestartOK || len(got.Changes) != 2 || !got.Changes[1].Reset {
		t.Fatalf("要求 %+v", got)
	}
	select {
	case <-after:
	case <-time.After(2 * time.Second):
		t.Fatal("応答の後の処理が呼ばれません")
	}
	// 誤りの応答は Code も返る
	resp, err = Call(path, Request{Cmd: "status"})
	if err == nil || resp.Code != "invalid" {
		t.Fatalf("誤りの応答 %+v %v", resp, err)
	}
	// by の形が不正なら処理に渡さない
	got = Request{}
	resp, _ = Call(path, Request{Cmd: "status", By: "Bad Name"})
	if resp.Code != "invalid" || got.Cmd != "" {
		t.Fatalf("不正な by が通りました %+v", resp)
	}
}

func TestCallWithoutGateway(t *testing.T) {
	_, err := Call(filepath.Join(t.TempDir(), "none.sock"), Request{Cmd: "status"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}
