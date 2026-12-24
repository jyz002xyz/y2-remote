package server

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// lockedBuffer collects logs written from multiple goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func dialWS(t *testing.T, url string, c *http.Cookie) *websocket.Conn {
	t.Helper()
	return dialWSQuery(t, url, "", c)
}

func dialWSQuery(t *testing.T, url, query string, c *http.Cookie) *websocket.Conn {
	t.Helper()
	h := http.Header{}
	h.Set("Origin", "http://localhost:8443")
	h.Set("Cookie", c.String())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(url, "http://", "ws://", 1)+"/ws"+query, &websocket.DialOptions{HTTPHeader: h, Host: "localhost:8443", Subprotocols: wsProtocols(c)})
	if err != nil {
		t.Fatal(err)
	}
	return ws
}

// Shutdown (TERM) returns only after the connected session is closed (statistics, peer shutdown, disconnect record),
// and new connections are refused afterwards
func TestShutdownClosesSessionsFirst(t *testing.T) {
	s := newTestServer(t, base())
	logs := &lockedBuffer{}
	s.log = slog.New(slog.NewTextHandler(logs, nil))
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()

	ws := dialWS(t, srv.URL, c)
	defer ws.CloseNow()
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		cur := s.cur
		s.mu.Unlock()
		if cur != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("session is not registered")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The client receives a shutdown notice
	got := make(chan signalMsg, 1)
	go func() {
		var m signalMsg
		if err := wsjson.Read(context.Background(), ws, &m); err == nil {
			got <- m
		}
	}()

	s.shutdown(srv.Config)

	out := logs.String()
	if !strings.Contains(out, "client disconnected") {
		t.Fatalf("session not closed when shutdown returned:\n%s", out)
	}
	if strings.Index(out, "client disconnected") > strings.Index(out, "sessions closed") {
		t.Fatalf("shutdown proceeded before the session finished closing:\n%s", out)
	}
	select {
	case m := <-got:
		if m.Code != "shutdown" {
			t.Fatalf("not a shutdown notice: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown notice not received")
	}
	s.mu.Lock()
	cur, closing := s.cur, s.closing
	s.mu.Unlock()
	if cur != nil || !closing {
		t.Fatalf("cur=%v closing=%v", cur, closing)
	}

	// A connection arriving during shutdown is closed without being registered as a session
	srv2 := httptest.NewServer(s.Handler())
	defer srv2.Close()
	ws2 := dialWS(t, srv2.URL, c)
	defer ws2.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _, err := ws2.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusGoingAway {
		t.Fatalf("connection during shutdown was not closed: %v", err)
	}
	s.mu.Lock()
	cur = s.cur
	s.mu.Unlock()
	if cur != nil {
		t.Fatal("connection during shutdown was registered as a session")
	}
}
