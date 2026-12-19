package server

import (
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

// Limits on HTTP connections (the gateway serves one owner, so these are far above normal use).
const (
	maxConns       = 256      // simultaneous HTTP connections (all listeners together, including the WebSocket)
	maxHeaderBytes = 16 << 10 // request line and headers
)

// connLimit caps the number of open connections. When the limit is reached, a new connection replaces the oldest
// one that is not a WebSocket (an idle keep-alive connection or one still sending its request), so that holding
// many connections open cannot keep the owner out: each new connection gets in, and the slots that an attacker
// holds are the first to go. WebSocket connections (already authenticated) are never closed for this; if every
// slot is a WebSocket, the new connection is closed instead.
type connLimit struct {
	max int
	log *slog.Logger

	mu    sync.Mutex
	conns map[*limitedConn]struct{}
	last  time.Time // last warning (at most one per minute)
}

func newConnLimit(max int, log *slog.Logger) *connLimit {
	return &connLimit{max: max, log: log, conns: make(map[*limitedConn]struct{})}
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
	c.mu.Lock()
	var victim *limitedConn
	if len(c.conns) >= c.max {
		for lc := range c.conns {
			if !lc.hijacked && (victim == nil || lc.accepted.Before(victim.accepted)) {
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
	lc := &limitedConn{Conn: conn, c: c, accepted: time.Now()}
	c.conns[lc] = struct{}{}
	c.mu.Unlock()
	if victim != nil {
		_ = victim.Conn.Close()
		c.warn(victim.RemoteAddr(), "too many HTTP connections; closing the oldest")
	}
	return lc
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
		c.mu.Lock()
		lc.hijacked = true
		c.mu.Unlock()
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
	accepted time.Time
	hijacked bool // guarded by c.mu
	once     sync.Once
}

func (lc *limitedConn) Close() error {
	err := lc.Conn.Close()
	lc.once.Do(func() { lc.c.remove(lc) })
	return err
}
