package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
)

// fakeGateway は管理用ソケットを模し、受け取った要求を覚える。
func fakeGateway(t *testing.T, h admin.HandlerFunc) (string, *[]admin.Request) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rt", "admin.sock")
	srv, err := admin.Listen(path, func(bool, string) (admin.Response, error) { return admin.Response{}, nil }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var got []admin.Request
	srv.SetHandler(func(r admin.Request) admin.Response { got = append(got, r); return h(r) })
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx)
	t.Cleanup(func() { cancel(); srv.Close() })
	return path, &got
}

// TestMain は、万一の誤りでも常駐のゲートウェイの管理用ソケットに触れないよう、XDG_RUNTIME_DIR を一時のものにする。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "y2-remotectl-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_RUNTIME_DIR", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func newCLI(sock, input string, tty bool) (*cli, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return &cli{sock: sock, out: &out, errOut: &errOut, in: strings.NewReader(input), isTTY: tty,
		wait: 2 * time.Second, poll: 20 * time.Millisecond, stateFn: func() (string, error) { return "", nil }}, &out, &errOut
}

func restartHandler(r admin.Request) admin.Response {
	switch r.Cmd {
	case "config_validate":
		return admin.Response{Result: &admin.Result{OK: true, Restart: true, Changes: []admin.ValueChange{{Key: "ice-port", Old: "8444", New: "18444"}}}}
	case "status":
		return admin.Response{Status: &admin.Status{PID: 1, Clients: 2, TrialPeriod: 120,
			Trial: &admin.Trial{Phase: "trial", RemainingMS: 119000, Changes: []admin.ValueChange{{Key: "ice-port", Old: "8444", New: "18444"}}}}}
	case "config_set":
		return admin.Response{Result: &admin.Result{OK: true, Restart: true, Applied: true}}
	}
	return admin.Response{Code: "invalid", Error: "未知"}
}

func TestAdminSocketFlagKeepsGivenPath(t *testing.T) {
	c, _, _ := newCLI("/given.sock", "", false)
	c.run([]string{"status"})
	if c.sock != "/given.sock" {
		t.Fatalf("ソケットが %s に変わりました", c.sock)
	}
	c.run([]string{"status", "--admin-socket", "/other.sock"})
	if c.sock != "/other.sock" {
		t.Fatalf("--admin-socket が効きません: %s", c.sock)
	}
}

func TestUsageAndExitCodes(t *testing.T) {
	c, _, _ := newCLI("/nonexistent.sock", "", false)
	if code := c.run([]string{}); code != exitUsage {
		t.Fatalf("引数なし %d", code)
	}
	if code := c.run([]string{"config", "set", "novalue"}); code != exitUsage {
		t.Fatalf("= なし %d", code)
	}
	if code := c.run([]string{"config", "frob"}); code != exitUsage {
		t.Fatalf("未知の命令 %d", code)
	}
	c, _, errOut := newCLI(filepath.Join(t.TempDir(), "none.sock"), "", false)
	if code := c.run([]string{"status"}); code != exitNoGW || !strings.Contains(errOut.String(), "systemctl --user start") {
		t.Fatalf("ゲートウェイなし %d %s", code, errOut)
	}
}

func TestSetRestartNeedsYesWhenNotTTY(t *testing.T) {
	sock, got := fakeGateway(t, restartHandler)
	c, _, errOut := newCLI(sock, "", false)
	if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitUsage || !strings.Contains(errOut.String(), "--yes") {
		t.Fatalf("端末でないのに進みました %d %s", code, errOut)
	}
	for _, r := range *got {
		if r.Cmd == "config_set" {
			t.Fatal("config_set を送りました")
		}
	}
}

func TestSetRestartDeclined(t *testing.T) {
	sock, got := fakeGateway(t, restartHandler)
	c, _, errOut := newCLI(sock, "n\n", true)
	if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitDeclined {
		t.Fatalf("取りやめ %d %s", code, errOut)
	}
	if !strings.Contains(errOut.String(), "接続中の端末（2 台）は切れます") {
		t.Fatalf("確認の文 %s", errOut)
	}
	for _, r := range *got {
		if r.Cmd == "config_set" {
			t.Fatal("取りやめたのに config_set を送りました")
		}
	}
}

func TestSetRestartAcceptedWaitsForTrial(t *testing.T) {
	sock, got := fakeGateway(t, restartHandler)
	c, out, errOut := newCLI(sock, "y\n", true)
	if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitOK {
		t.Fatalf("変更 %d %s", code, errOut)
	}
	if !strings.Contains(out.String(), "新しい設定で起動しました") || !strings.Contains(out.String(), "残り 119 秒") {
		t.Fatalf("出力 %s", out)
	}
	var set *admin.Request
	for i := range *got {
		if (*got)[i].Cmd == "config_set" {
			set = &(*got)[i]
		}
	}
	if set == nil || !set.RestartOK || set.By != "y2-remotectl" || set.Changes[0].Key != "ice-port" {
		t.Fatalf("config_set %+v", set)
	}
}

func TestValidationErrorAndJSON(t *testing.T) {
	sock, _ := fakeGateway(t, func(r admin.Request) admin.Response {
		return admin.Response{Result: &admin.Result{OK: false, Errors: []admin.FieldError{{Key: "listen", Message: "1024 未満のポート（80）は使えません"}}}}
	})
	c, _, errOut := newCLI(sock, "", false)
	if code := c.run([]string{"config", "set", "listen=127.0.0.1:80", "--yes"}); code != exitUsage || !strings.Contains(errOut.String(), "1024 未満") {
		t.Fatalf("検証の誤り %d %s", code, errOut)
	}
	c, out, _ := newCLI(sock, "", false)
	c.json = true
	c.run([]string{"config", "set", "listen=127.0.0.1:80"})
	if !strings.Contains(out.String(), `"errors"`) {
		t.Fatalf("JSON %s", out)
	}
}
