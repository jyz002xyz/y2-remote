package rtc

import (
	"net"
	"net/netip"
	"sync"
	"time"
)

// Limits on ICE-TCP connections. One browser opens a few (one per network path), and most sessions use UDP.
const (
	maxICETCP      = 128
	maxICETCPPerIP = 16

	iceTCPFirstSTUN = 5 * time.Second  // a browser sends its first STUN request as soon as it is connected
	iceTCPUnclaimed = 10 * time.Second // the request may arrive before the offer has been handled
)

// tcpLimit caps the number of open ICE-TCP connections, in total and per address. When a limit is reached, a new
// connection replaces the oldest one (of the same address for the limit per address) that does not carry a session,
// so that holding connections open cannot keep others out.
type tcpLimit struct {
	net.Listener
	max, perIP int

	mu    sync.Mutex
	conns map[*tcpConn]struct{}
	seq   uint64
}

type tcpConn struct {
	net.Conn
	l      *tcpLimit
	remote netip.AddrPort
	seq    uint64
	inUse  bool // selected by ICE for a session (guarded by l.mu)
}

func newTCPLimit(l net.Listener, max, perIP int) *tcpLimit {
	return &tcpLimit{Listener: l, max: max, perIP: perIP, conns: map[*tcpConn]struct{}{}}
}

func (l *tcpLimit) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if tc := l.add(c); tc != nil {
			return tc, nil
		}
		_ = c.Close()
	}
}

// add registers c, making room if needed. It returns nil if every connection that c could replace is in use.
func (l *tcpLimit) add(c net.Conn) *tcpConn {
	tc := &tcpConn{Conn: c, l: l, remote: addrPort(c.RemoteAddr())}
	l.mu.Lock()
	var oldest, oldestSame *tcpConn
	same := 0
	for o := range l.conns {
		isSame := o.remote.Addr() == tc.remote.Addr()
		if isSame {
			same++
		}
		if o.inUse {
			continue
		}
		if oldest == nil || o.seq < oldest.seq {
			oldest = o
		}
		if isSame && (oldestSame == nil || o.seq < oldestSame.seq) {
			oldestSame = o
		}
	}
	var victim *tcpConn
	full := false
	switch {
	case same >= l.perIP:
		victim, full = oldestSame, true
	case len(l.conns) >= l.max:
		victim, full = oldest, true
	}
	if full && victim == nil {
		l.mu.Unlock()
		return nil
	}
	if victim != nil {
		delete(l.conns, victim)
	}
	l.seq++
	tc.seq = l.seq
	l.conns[tc] = struct{}{}
	l.mu.Unlock()
	if victim != nil {
		_ = victim.Conn.Close()
	}
	return tc
}

// use marks the connection from remote (if there is one) as carrying a session.
func (l *tcpLimit) use(remote netip.AddrPort) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for c := range l.conns {
		if c.remote == remote {
			c.inUse = true
		}
	}
}

func (c *tcpConn) Close() error {
	c.l.mu.Lock()
	delete(c.l.conns, c)
	c.l.mu.Unlock()
	return c.Conn.Close()
}

func addrPort(a net.Addr) netip.AddrPort {
	t, ok := a.(*net.TCPAddr)
	if !ok {
		return netip.AddrPort{}
	}
	p := t.AddrPort()
	return netip.AddrPortFrom(p.Addr().Unmap().WithZone(""), p.Port())
}
