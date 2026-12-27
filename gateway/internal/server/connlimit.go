package server

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
)

// Limits on HTTP connections (the gateway serves one owner, so these are far above normal use).
const (
	maxConns          = 256      // simultaneous HTTP connections (all listeners together, including the WebSocket)
	maxConnsPerSource = 64       // of these, from one source (netutil.Source); not applied to loopback
	fewConns          = 8        // a source with no more than this many does not make room for others before older ones do
	maxHeaderBytes    = 16 << 10 // request line and headers
)

// connLimit caps the number of open connections, in total and per source. When a limit is reached, a new connection
// replaces the oldest one that is not a WebSocket (an idle keep-alive connection or one still sending its request), so
// that holding many connections open cannot keep the owner out: each new connection gets in. At the limit per source it
// is the oldest one of the same source, at the limit in total the oldest one of the source that holds the most, so the
// connections of other sources stay. When no source holds more than a browser opens to load the page (fewConns), it is
// the oldest one of all: otherwise many sources that hold one connection each would leave the owner's browser as the
// one with the most. WebSocket connections (already authenticated) are never closed for this; if there
// is nothing to replace, the new connection is closed instead.
//
// Loopback has no limit of its own, because everything relayed by tailscale serve comes from there.
type connLimit struct {
	max, perSource int
	vpn            netip.Prefix // see netutil.Source
	log            *slog.Logger

	mu    sync.Mutex
	conns map[*limitedConn]struct{}
	seq   uint64
	last  time.Time // last warning (at most one per minute)
}

func newConnLimit(max, perSource int, log *slog.Logger) *connLimit {
	return &connLimit{max: max, perSource: perSource, log: log, conns: make(map[*limitedConn]struct{})}
}

func (c *connLimit) wrap(l net.Listener) net.Listener { return &limitedListener{Listener: l, c: c} }

type limitedListener struct {
	net.Listener
	c *connLimit
}

func (l *limitedListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if lc := l.c.add(conn); lc != nil {
			return lc, nil
		}
	}
}

// add registers a new connection, making room by closing the oldest replaceable one. It returns nil (after closing
// conn) if there is no room.
func (c *connLimit) add(conn net.Conn) *limitedConn {
	src := netutil.Source(conn.RemoteAddr().String(), c.vpn)
	c.mu.Lock()
	var victim *limitedConn
	if full, any, from := c.fullLocked(src); full {
		for lc := range c.conns {
			if (any || lc.source == from) && !lc.hijacked && (victim == nil || lc.seq < victim.seq) {
				victim = lc
			}
		}
		if victim == nil {
			c.mu.Unlock()
			_ = conn.Close()
			c.warn(conn.RemoteAddr(), "too many WebSocket connections; closing the new connection")
			return nil
		}
		delete(c.conns, victim)
	}
	c.seq++
	lc := &limitedConn{Conn: conn, c: c, source: src, seq: c.seq}
	c.conns[lc] = struct{}{}
	c.mu.Unlock()
	if victim != nil {
		_ = victim.Conn.Close()
		c.warn(victim.RemoteAddr(), "too many HTTP connections; closing the oldest")
	}
	return lc
}

// fullLocked reports whether a new connection from src needs a slot of another one, and the source to take it from
// (or any source).
func (c *connLimit) fullLocked(src string) (full, any bool, from string) {
	same := 0
	replaceable := map[string]int{}
	for lc := range c.conns {
		if lc.source == src {
			same++
		}
		if !lc.hijacked {
			replaceable[lc.source]++
		}
	}
	if src != netutil.LoopbackSource && same >= c.perSource {
		return true, false, src
	}
	if len(c.conns) < c.max {
		return false, false, ""
	}
	// Among sources that hold the same number, the new connection's own source goes first
	from = src
	for s, n := range replaceable {
		if n > replaceable[from] {
			from = s
		}
	}
	return true, replaceable[from] <= fewConns, from
}

func (c *connLimit) remove(lc *limitedConn) {
	c.mu.Lock()
	delete(c.conns, lc)
	c.mu.Unlock()
}

func (c *connLimit) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.conns)
}

// connState is the http.Server ConnState hook: it marks connections taken over by the WebSocket.
func (c *connLimit) connState(conn net.Conn, state http.ConnState) {
	if state != http.StateHijacked {
		return
	}
	if u, ok := conn.(interface{ NetConn() net.Conn }); ok { // TLS
		conn = u.NetConn()
	}
	if lc, ok := conn.(*limitedConn); ok {
		lc.c.mu.Lock() // not c: there is one limit per network
		lc.hijacked = true
		lc.c.mu.Unlock()
	}
}

func (c *connLimit) warn(remote net.Addr, msg string) {
	c.mu.Lock()
	if time.Since(c.last) < time.Minute {
		c.mu.Unlock()
		return
	}
	c.last = time.Now()
	c.mu.Unlock()
	c.log.Warn(msg, "limit", c.max, "remote", remote.String())
}

type limitedConn struct {
	net.Conn
	c        *connLimit
	source   string
	seq      uint64 // order of arrival
	hijacked bool   // guarded by c.mu
	once     sync.Once
}

func (lc *limitedConn) Close() error {
	err := lc.Conn.Close()
	lc.once.Do(func() { lc.c.remove(lc) })
	return err
}
