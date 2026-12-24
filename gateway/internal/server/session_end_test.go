package server

import (
	"bufio"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func currentSession(t *testing.T, s *Server, not *session) *session {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		c := s.cur
		s.mu.Unlock()
		if c != nil && c != not {
			return c
		}
	}
	t.Fatal("no current session")
	return nil
}

// Connecting again does not restart the idle time of the login session; "Reconnect" does
func TestIdleTimeSpansConnections(t *testing.T) {
	s := newTestServer(t, base())
	c := login(t, s)
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ws1 := dialWS(t, srv.URL, c)
	defer ws1.CloseNow()
	first := currentSession(t, s, nil)
	time.Sleep(50 * time.Millisecond)

	ws2 := dialWS(t, srv.URL, c) // replaces the first one
	second := currentSession(t, s, first)
	if !second.active().Equal(first.started) {
		t.Fatalf("replacing the connection moved the idle time by %v", second.active().Sub(first.started))
	}
	ws2.CloseNow()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		s.mu.Lock()
		gone := s.cur == nil
		s.mu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still connected")
		}
	}
	ws3 := dialWS(t, srv.URL, c) // after a disconnect
	defer ws3.CloseNow()
	third := currentSession(t, s, second)
	if !third.active().Equal(first.started) {
		t.Fatalf("connecting again moved the idle time by %v", third.active().Sub(first.started))
	}
	ws4 := dialWSQuery(t, srv.URL, "?resume=1", c)
	defer ws4.CloseNow()
	if fourth := currentSession(t, s, third); !fourth.active().Equal(fourth.started) {
		t.Fatal("\"Reconnect\" does not count as activity")
	}
}

type hijackHook struct {
	http.ResponseWriter
	before func()
}

func (h hijackHook) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.before()
	return h.ResponseWriter.(http.Hijacker).Hijack()
}
func (h hijackHook) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// A login session revoked while its connection is being accepted does not stay connected
func TestRevokedWhileConnecting(t *testing.T) {
	s := newTestServer(t, base())
	s.auth.Sessions.OnRevoke = s.onSessionRevoked
	c := login(t, s)
	h := s.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(hijackHook{w, func() { s.auth.Sessions.Revoke(c.Value) }}, r)
	}))
	defer srv.Close()
	ws := dialWS(t, srv.URL, c)
	defer ws.CloseNow()
	ctx := t.Context()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("still connected after the login session was revoked")
	}
}

// With TLS too, each connection carries one request at a time (maxConns bounds the requests)
func TestNoHTTP2(t *testing.T) {
	ts := httptest.NewUnstartedServer(nil)
	cert := httptest.NewTLSServer(nil)
	defer cert.Close()
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	srv.TLSConfig = &tls.Config{Certificates: cert.TLS.Certificates}
	defer srv.Close()
	go srv.ServeTLS(ts.Listener, "", "")
	conn, err := tls.Dial("tcp", ts.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}}) // a test certificate on loopback
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if p := conn.ConnectionState().NegotiatedProtocol; p != "http/1.1" {
		t.Fatalf("negotiated %q", p)
	}
}
