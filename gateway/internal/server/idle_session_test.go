package server

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
)

// The idle disconnect also ends the login session: the client is told "idle" (and nothing else), and the cookie no
// longer works, so connecting again needs the passkey
func TestIdleDisconnectEndsLoginSession(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, nil))
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ws := dialWS(t, srv.URL, c)
	defer ws.CloseNow()

	var cur *session
	for deadline := time.Now().Add(2 * time.Second); cur == nil; {
		s.mu.Lock()
		cur = s.cur
		s.mu.Unlock()
		if cur == nil {
			if time.Now().After(deadline) {
				t.Fatal("session is not registered")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	msgs := make(chan signalMsg, 4)
	go func() {
		for {
			var m signalMsg
			if err := wsjson.Read(context.Background(), ws, &m); err != nil {
				close(msgs)
				return
			}
			msgs <- m
		}
	}()

	w := &idleWatch{timeout: MinIdleTimeout, warn: time.Second}
	disconnected := false
	for i := 0; i < 3 && !disconnected; i++ {
		disconnected = s.checkIdle(cur, w, time.Now().Add(time.Hour))
	}
	if !disconnected {
		t.Fatal("the idle check did not disconnect")
	}
	var got []string
	for m := range msgs {
		got = append(got, m.Code)
	}
	if len(got) != 1 || got[0] != "idle" {
		t.Fatalf("messages to the client: %v (want only idle)", got)
	}
	if _, ok := s.auth.Sessions.Get(c.Value); ok {
		t.Fatal("the login session is still valid after the idle disconnect")
	}
	if !strings.Contains(logs.String(), "ended the login session after the idle disconnect") {
		t.Fatalf("not logged:\n%s", logs.String())
	}
}
