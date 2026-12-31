package server

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
)

// givenPorts are the ports that freePort has returned
var givenPorts sync.Map

// freePort returns a TCP port that is free on 127.0.0.1 (and, if available, on ::1) at the time of the call. It never
// returns a port twice: the system may, and then a gateway got the same port for its page and for ICE, or two tests that
// run at the same time got one.
func freePort(t *testing.T) int {
	t.Helper()
	for range 100 {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := l.Addr().(*net.TCPAddr).Port
		l.Close()
		if _, given := givenPorts.LoadOrStore(p, true); given {
			continue
		}
		if l6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(p))); err == nil {
			l6.Close()
			return p
		} else if !netutil.IsAddrInUse(err) {
			return p // no IPv6 loopback
		}
	}
	t.Fatal("no free port")
	return 0
}

func TestFreePortGivesEachPortOnce(t *testing.T) {
	seen := map[int]bool{}
	for range 1000 {
		p := freePort(t)
		if seen[p] {
			t.Fatalf("port %d twice", p)
		}
		seen[p] = true
	}
}

func hasIPv6Loopback() bool {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	l.Close()
	return true
}

func listenServer(t *testing.T, listen string) *Server {
	t.Helper()
	cfg := base()
	cfg.Listen = listen
	plan, err := MakePlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{cfg: cfg, plan: plan, log: slog.New(slog.DiscardHandler)}
}

// On loopback the gateway holds the port on both 127.0.0.1 and ::1, whichever -listen names
func TestLoopbackListensOnBothAddresses(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		if host == "::1" && !hasIPv6Loopback() {
			continue
		}
		p := freePort(t)
		s := listenServer(t, net.JoinHostPort(host, strconv.Itoa(p)))
		lns, err := s.listen()
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, l := range lns {
			got[l.Addr().String()] = true
		}
		want := []string{net.JoinHostPort("127.0.0.1", strconv.Itoa(p))}
		if hasIPv6Loopback() {
			want = append(want, net.JoinHostPort("::1", strconv.Itoa(p)))
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("-listen %s: not listening on %s (%v)", host, w, got)
			}
		}
		if lns[0].Addr().String() != s.cfg.Listen {
			t.Errorf("the first listener should be -listen: %s", lns[0].Addr())
		}
		for _, l := range lns {
			l.Close()
		}
	}
}

// If the port is already taken on the other loopback address, the gateway refuses to start (and releases what it
// had opened)
func TestLoopbackRefusesWhenOtherAddressIsTaken(t *testing.T) {
	if !hasIPv6Loopback() {
		t.Skip("no IPv6 loopback")
	}
	p := freePort(t)
	other, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(p)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	s := listenServer(t, net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
	if _, err := s.listen(); !netutil.IsAddrInUse(err) {
		t.Fatalf("should refuse to start: %v", err)
	}
	// 127.0.0.1 was released again
	l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
	if err != nil {
		t.Fatalf("127.0.0.1 was not released: %v", err)
	}
	l.Close()
}

// At the limit a new connection replaces the oldest one that is not a WebSocket; if all are WebSockets, the new
// connection is closed. Closing a connection frees its slot
func TestConnLimit(t *testing.T) {
	inner, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := newConnLimit(2, 2, slog.New(slog.DiscardHandler))
	l := c.wrap(inner)
	defer l.Close()
	accepted := make(chan net.Conn, 8)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	dial := func() net.Conn {
		conn, err := net.Dial("tcp4", inner.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	closed := func(conn net.Conn) bool {
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, err := conn.Read(make([]byte, 1))
		return err == io.EOF
	}
	a := dial()
	defer a.Close()
	sa := <-accepted
	time.Sleep(5 * time.Millisecond)
	b := dial()
	defer b.Close()
	sb := <-accepted
	// A third connection replaces the oldest (a)
	cc := dial()
	defer cc.Close()
	sc := <-accepted
	if !closed(a) {
		t.Fatal("the oldest connection should have been closed")
	}
	if n := c.count(); n != 2 {
		t.Fatalf("open connections: %d", n)
	}
	sa.Close() // closing an already replaced connection does not free another slot
	if n := c.count(); n != 2 {
		t.Fatalf("open connections after closing a replaced one: %d", n)
	}
	// WebSocket connections are kept: with both slots taken over, a new connection is closed
	c.connState(sb, http.StateHijacked)
	c.connState(sc, http.StateHijacked)
	d := dial()
	defer d.Close()
	if !closed(d) {
		t.Fatal("a new connection should be closed when every slot is a WebSocket")
	}
	select {
	case conn := <-accepted:
		t.Fatalf("unexpected connection %v", conn.RemoteAddr())
	default:
	}
	// Closing one frees its slot
	sb.Close()
	e := dial()
	defer e.Close()
	select {
	case conn := <-accepted:
		conn.Close()
	case <-time.After(2 * time.Second):
		t.Fatal("closing a connection should free a slot")
	}
	sc.Close()
}

// The HTTP server limits slow and idle connections and the header size
func TestHTTPServerLimits(t *testing.T) {
	srv := newHTTPServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadTimeout <= 0 || srv.WriteTimeout <= 0 || srv.IdleTimeout <= 0 || srv.MaxHeaderBytes <= 0 || srv.MaxHeaderBytes > 64<<10 {
		t.Fatalf("limits: %+v", srv)
	}
	ts := httptest.NewUnstartedServer(http.NotFoundHandler())
	ts.Config = newHTTPServer(http.NotFoundHandler())
	ts.Start()
	defer ts.Close()
	req, _ := http.NewRequest("GET", ts.URL+"/", nil)
	req.Header.Set("X-Big", stringOf('a', 2*maxHeaderBytes))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("an oversized header: %d", resp.StatusCode)
	}
}

func stringOf(c byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}
