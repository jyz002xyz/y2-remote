//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/grants"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell/shelltest"
	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestShellCommands(t *testing.T) {
	const rpID, origin = "localhost", "http://localhost:8443"
	dir, err := os.MkdirTemp("", "y2")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock, creds := filepath.Join(dir, "r", "s.sock"), filepath.Join(dir, "cred")
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		c := &cli{lang: "en", out: &out, errOut: &out, in: strings.NewReader(""), shellSock: sock}
		return c.run(append([]string{"shell"}, args...)), out.String()
	}
	if code, out := run(); code != exitNoGW || !strings.Contains(out, "Terminals are off") {
		t.Fatalf("no service: %d %s", code, out)
	}
	svc, err := shell.NewService(shell.Config{RPID: rpID, Origins: []string{origin}, CredDir: creds, Starter: &shelltest.Echo{},
		Lock: func(context.Context) shell.LockState { return shell.LockOff }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	l, err := ipc.ListenSameUser(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- svc.Serve(ctx, l) }()
	defer func() { cancel(); <-done }()

	if code, out := run("status"); code != exitOK || !strings.Contains(out, "Passkeys:") {
		t.Errorf("no passkeys yet: %d %s", code, out)
	}
	st, err := auth.OpenStore(creds, rpID)
	if err != nil {
		t.Fatal(err)
	}
	phone := shelltest.NewPasskey(t, st, rpID, origin, "phone")
	a := shelltest.NewPasskey(t, st, rpID, origin, "tablet")
	b := *a
	b.ID = []byte("another one called tablet")
	rec, _ := st.Get(a.ID)
	rec.Credential.ID = b.ID
	if err := st.Add(rec); err != nil {
		t.Fatal(err)
	}

	allowed := func() (ids []string) {
		code, out := run("status", "--json")
		var v struct {
			Passkeys []shellPasskey `json:"passkeys"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || code != exitOK || len(v.Passkeys) != 3 {
			t.Fatalf("%d %v %s", code, err, out)
		}
		for _, k := range v.Passkeys {
			if k.Allowed {
				ids = append(ids, k.ID)
			}
		}
		return ids
	}
	if ids := allowed(); ids != nil {
		t.Fatalf("allowed from the start: %v", ids)
	}
	for _, bad := range []string{"tablet", "nobody", "", a.EncodedID()[:3]} { // twice, not at all, and too short for an ID
		if code, out := run("allow", bad); code != exitFail {
			t.Errorf("allow %q: %d %s", bad, code, out)
		}
	}
	if code, out := run("allow", "phone"); code != exitOK || !strings.Contains(out, "everything that you can") || !strings.Contains(out, "Passkey "+phone.EncodedID()[:12]+", enrolled on 20") {
		t.Errorf("%d %s", code, out)
	}
	if code, out := run("allow", b.EncodedID()[:12]); code != exitOK {
		t.Errorf("%d %s", code, out)
	}
	if ids := allowed(); len(ids) != 2 || ids[0] != phone.EncodedID() || ids[1] != b.EncodedID() {
		t.Errorf("%v", ids)
	}
	if fi, err := os.Stat(grants.Path(creds, rpID)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
	// The entries of passkeys that are gone go away with the next change
	f, err := grants.Load(creds, rpID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Set(creds, "gone", []byte("its key"), grants.Shell, true); err != nil {
		t.Fatal(err)
	}
	if code, _ := run("deny", "phone"); code != exitOK || len(allowed()) != 1 {
		t.Error("deny")
	}
	if f, err = grants.Load(creds, rpID); err != nil || len(f.Passkeys) != 1 {
		t.Errorf("%+v %v", f, err)
	}
	if code, _ := run("close"); code != exitOK {
		t.Error("close")
	}
	for _, bad := range [][]string{{"allow"}, {"open"}, {"deny", "a", "b"}} {
		if code, _ := run(bad...); code != exitUsage {
			t.Errorf("%v: %d", bad, code)
		}
	}
}
