package admin

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestEnrollOverSocket(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rt", "y2-remote")
	path := filepath.Join(dir, "admin.sock")
	var gotAdmin, gotFirst bool
	var gotLabel string
	srv, err := Listen(path, func(a, f bool, l string) (Response, error) {
		gotAdmin, gotFirst, gotLabel = a, f, l
		if l == "bad" {
			return Response{}, errors.New("invalid label")
		}
		return Response{Token: "tok", Expires: time.Now().Add(10 * time.Minute), URLs: []string{"http://localhost:8443/enroll#token=tok"}, RPID: "localhost", Admin: a, Label: l}, nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	// Socket 0600, directory 0700 (on Windows a named pipe with a DACL for this user; tested in the ipc module)
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o600 {
			t.Fatalf("socket mode %v", fi.Mode())
		}
		if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
			t.Fatalf("directory mode %v", di.Mode())
		}
	}

	if _, err := Enroll(path, false, true, ""); err != nil || gotAdmin || !gotFirst {
		t.Fatalf("first: admin=%v first=%v %v", gotAdmin, gotFirst, err)
	}
	r, err := Enroll(path, true, false, "security-key")
	if err != nil {
		t.Fatal(err)
	}
	if !gotAdmin || gotFirst || gotLabel != "security-key" || r.Token != "tok" || len(r.URLs) != 1 || !r.Admin {
		t.Fatalf("response %+v (admin=%v label=%q)", r, gotAdmin, gotLabel)
	}
	if _, err := Enroll(path, false, false, "bad"); err == nil {
		t.Fatal("the gateway-side error was not propagated")
	}

	// A second listener is refused (gateway started twice)
	if _, err := Listen(path, nil, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("a second listener on the same path was allowed")
	}
}

// Invalid requests get an error response and the listener keeps going
func TestBadRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	srv, err := Listen(path, func(bool, bool, string) (Response, error) { return Response{Token: "t"}, nil }, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)
	for _, req := range []string{"not json\n", `{"cmd":"shutdown"}` + "\n", `{"cmd":"enroll","x":1}` + "\n"} {
		c, err := ipc.DialSameUser(path) // a Unix socket, or the same-user named pipe on Windows
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte(req))
		buf := make([]byte, 512)
		n, _ := c.Read(buf)
		c.Close()
		if n == 0 || !strings.Contains(string(buf[:n]), `"error"`) {
			t.Errorf("%q: response %q", req, buf[:n])
		}
	}
	if r, err := Enroll(path, false, false, ""); err != nil || r.Token != "t" {
		t.Fatalf("should still work after invalid requests: %v", err)
	}
}

func TestEnrollWithoutGateway(t *testing.T) {
	if _, err := Enroll(filepath.Join(t.TempDir(), "none.sock"), false, false, ""); err == nil {
		t.Fatal("want an error without a gateway")
	}
}

func TestSettingsHandlerOverSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.sock")
	srv, err := Listen(path, func(bool, bool, string) (Response, error) { return Response{}, nil }, slog.New(slog.DiscardHandler))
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
		return Response{Code: "invalid", Error: "unknown"}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx)

	resp, err := Call(path, Request{Cmd: "config_set", By: "y2-remotectl", RestartOK: true, Changes: []Change{{Key: "ice-port", Value: "18444"}, {Key: "idle-warn", Reset: true}}})
	if err != nil || resp.Result == nil || !resp.Result.Restart {
		t.Fatalf("response %+v %v", resp, err)
	}
	if got.By != "y2-remotectl" || !got.RestartOK || len(got.Changes) != 2 || !got.Changes[1].Reset {
		t.Fatalf("request %+v", got)
	}
	select {
	case <-after:
	case <-time.After(2 * time.Second):
		t.Fatal("the after-response function was not called")
	}
	// Error responses also carry Code
	resp, err = Call(path, Request{Cmd: "status"})
	if err == nil || resp.Code != "invalid" {
		t.Fatalf("error response %+v %v", resp, err)
	}
	// An invalid by is not passed to the handler
	got = Request{}
	resp, _ = Call(path, Request{Cmd: "status", By: "Bad Name"})
	if resp.Code != "invalid" || got.Cmd != "" {
		t.Fatalf("invalid by was accepted %+v", resp)
	}
}

// A socket this user may not open is not reported as a gateway that does not run
func TestCallDenied(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs file permissions that apply to this user")
	}
	path := filepath.Join(t.TempDir(), "admin.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := Call(path, Request{Cmd: "status"}); !errors.Is(err, ErrDenied) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}

func TestCallWithoutGateway(t *testing.T) {
	_, err := Call(filepath.Join(t.TempDir(), "none.sock"), Request{Cmd: "status"})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err %v", err)
	}
}
