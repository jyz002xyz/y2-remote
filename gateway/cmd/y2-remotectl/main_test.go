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
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeGateway imitates the admin socket and records the requests it receives.
func fakeGateway(t *testing.T, h admin.HandlerFunc) (string, *[]admin.Request) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rt", "admin.sock")
	srv, err := admin.Listen(path, func(bool, bool, string) (admin.Response, error) { return admin.Response{}, nil }, slog.New(slog.DiscardHandler))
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

// TestMain points XDG_RUNTIME_DIR, XDG_CONFIG_HOME, XDG_STATE_HOME and HOME at temporary directories, so that even a
// mistake in a test cannot reach the resident gateway's admin socket, configuration or state.
func TestMain(m *testing.M) {
	done := ipc.TestSandbox()
	code := m.Run()
	done()
	os.Exit(code)
}

func newCLI(sock, input string, tty bool) (*cli, *bytes.Buffer, *bytes.Buffer) {
	return newCLILang("en", sock, input, tty)
}

func newCLILang(lang, sock, input string, tty bool) (*cli, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	return &cli{sock: sock, lang: lang, out: &out, errOut: &errOut, in: strings.NewReader(input), isTTY: tty,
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
	return admin.Response{Code: "invalid", Error: "unknown"}
}

func TestAdminSocketFlagKeepsGivenPath(t *testing.T) {
	c, _, _ := newCLI("/given.sock", "", false)
	c.run([]string{"status"})
	if c.sock != "/given.sock" {
		t.Fatalf("socket changed to %s", c.sock)
	}
	c.run([]string{"status", "--admin-socket", "/other.sock"})
	if c.sock != "/other.sock" {
		t.Fatalf("--admin-socket has no effect: %s", c.sock)
	}
}

func TestUsageAndExitCodes(t *testing.T) {
	c, _, _ := newCLI("/nonexistent.sock", "", false)
	if code := c.run([]string{}); code != exitUsage {
		t.Fatalf("no arguments: %d", code)
	}
	if code := c.run([]string{"config", "set", "novalue"}); code != exitUsage {
		t.Fatalf("no '=': %d", code)
	}
	if code := c.run([]string{"config", "frob"}); code != exitUsage {
		t.Fatalf("unknown command: %d", code)
	}
	c, _, errOut := newCLI(filepath.Join(t.TempDir(), "none.sock"), "", false)
	if code := c.run([]string{"status"}); code != exitNoGW || !strings.Contains(errOut.String(), "systemctl --user start") {
		t.Fatalf("no gateway: %d %s", code, errOut)
	}
}

func TestSetRestartNeedsYesWhenNotTTY(t *testing.T) {
	sock, got := fakeGateway(t, restartHandler)
	c, _, errOut := newCLI(sock, "", false)
	if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitUsage || !strings.Contains(errOut.String(), "--yes") {
		t.Fatalf("went ahead without a terminal: %d %s", code, errOut)
	}
	for _, r := range *got {
		if r.Cmd == "config_set" {
			t.Fatal("config_set was sent")
		}
	}
}

func TestSetRestartDeclined(t *testing.T) {
	for lang, want := range map[string]string{"en": "Connected clients (2) will be disconnected", "ja": "接続中のデバイス（2 台）は切断されます"} {
		t.Run(lang, func(t *testing.T) {
			sock, got := fakeGateway(t, restartHandler)
			c, _, errOut := newCLILang(lang, sock, "n\n", true)
			if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitDeclined {
				t.Fatalf("declined: %d %s", code, errOut)
			}
			if !strings.Contains(errOut.String(), want) {
				t.Fatalf("prompt text: %s", errOut)
			}
			for _, r := range *got {
				if r.Cmd == "config_set" {
					t.Fatal("config_set was sent although the change was declined")
				}
			}
		})
	}
}

func TestSetRestartAcceptedWaitsForTrial(t *testing.T) {
	cases := []struct{ lang, answer, started, left string }{
		{"en", "y\n", "Started with the new settings", "119 s left"},
		{"ja", "y\n", "新しい設定で起動しました", "残り 119 秒"},
		{"ja", "はい\n", "新しい設定で起動しました", "残り 119 秒"},
	}
	for _, tc := range cases {
		t.Run(tc.lang+"/"+strings.TrimSpace(tc.answer), func(t *testing.T) {
			sock, got := fakeGateway(t, restartHandler)
			c, out, errOut := newCLILang(tc.lang, sock, tc.answer, true)
			if code := c.run([]string{"config", "set", "ice-port=18444"}); code != exitOK {
				t.Fatalf("change: %d %s", code, errOut)
			}
			if !strings.Contains(out.String(), tc.started) || !strings.Contains(out.String(), tc.left) {
				t.Fatalf("output: %s", out)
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
		})
	}
}

func TestValidationErrorAndJSON(t *testing.T) {
	sock, _ := fakeGateway(t, func(r admin.Request) admin.Response {
		return admin.Response{Result: &admin.Result{OK: false, Errors: []admin.FieldError{{Key: "listen", Message: "ports below 1024 cannot be used (80)"}}}}
	})
	c, _, errOut := newCLI(sock, "", false)
	if code := c.run([]string{"config", "set", "listen=127.0.0.1:80", "--yes"}); code != exitUsage || !strings.Contains(errOut.String(), "below 1024") {
		t.Fatalf("validation error: %d %s", code, errOut)
	}
	c, out, _ := newCLI(sock, "", false)
	c.json = true
	c.run([]string{"config", "set", "listen=127.0.0.1:80"})
	if !strings.Contains(out.String(), `"errors"`) {
		t.Fatalf("JSON %s", out)
	}
}

// TestJSONIsLanguageIndependent checks that --json output is identical in English and Japanese.
func TestJSONIsLanguageIndependent(t *testing.T) {
	sock, _ := fakeGateway(t, func(r admin.Request) admin.Response {
		switch r.Cmd {
		case "status":
			return admin.Response{Status: &admin.Status{PID: 7, Version: "v", Clients: 1, Helper: true}}
		case "config_get":
			return admin.Response{Items: []admin.Item{{Key: "idle-timeout", Value: "", Kind: "server", Source: "default"}}}
		}
		return admin.Response{Code: "invalid", Error: "unknown"}
	})
	for _, args := range [][]string{{"status", "--json"}, {"config", "list", "--json"}, {"config", "get", "idle-timeout", "--json"}} {
		var outs []string
		for _, lang := range []string{"en", "ja"} {
			c, out, _ := newCLILang(lang, sock, "", false)
			if code := c.run(args); code != exitOK {
				t.Fatalf("%v %s: %d", args, lang, code)
			}
			outs = append(outs, out.String())
		}
		if outs[0] != outs[1] {
			t.Fatalf("%v: JSON differs between languages:\n%s\n%s", args, outs[0], outs[1])
		}
	}
}

// TestHumanOutputFollowsLanguage checks a few human-readable lines in both languages.
func TestHumanOutputFollowsLanguage(t *testing.T) {
	sock, _ := fakeGateway(t, func(r admin.Request) admin.Response {
		switch r.Cmd {
		case "status":
			return admin.Response{Status: &admin.Status{PID: 7, Version: "v", Clients: 1, Helper: true}}
		case "config_get":
			return admin.Response{Items: []admin.Item{{Key: "idle-timeout", Value: "", Kind: "server", Source: "default", Restart: false}}}
		}
		return admin.Response{Code: "invalid", Error: "unknown"}
	})
	want := map[string][]string{
		"en": {"Gateway: running (PID 7", "Helper: connected", "# Server settings", "(empty)", "(default)"},
		"ja": {"ゲートウェイ: 動作中（PID 7", "ヘルパー: 接続中", "# サーバーの設定", "（空）", "(既定)"},
	}
	for lang, ws := range want {
		var all strings.Builder
		for _, args := range [][]string{{"status"}, {"config", "list"}} {
			c, out, _ := newCLILang(lang, sock, "", false)
			if code := c.run(args); code != exitOK {
				t.Fatalf("%v %s: %d", args, lang, code)
			}
			all.WriteString(out.String())
		}
		for _, w := range ws {
			if !strings.Contains(all.String(), w) {
				t.Errorf("%s: %q not found in:\n%s", lang, w, all.String())
			}
		}
	}
}
