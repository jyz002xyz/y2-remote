package netutil

import (
	"context"
	"net"
	"net/netip"
	"sync"
)

// Binding ties a socket to one network: only packets that arrive on the interface, from peers in the range, get in.
type Binding struct {
	Interface int // index
	Peers     netip.Prefix
}

func (b Binding) filter() *peerFilter {
	return &peerFilter{allow: b.Peers.Contains, msg: "ignoring traffic from an address outside the allowed network"}
}

// ListenBound opens a TCP listener restricted by b. Closing it also closes every connection it accepted.
func ListenBound(network, addr string, b Binding) (net.Listener, error) {
	l, err := boundConfig(b.Interface).Listen(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	return &closingListener{Listener: &filterListener{Listener: l, f: b.filter()}, conns: map[*closingConn]struct{}{}}, nil
}

// ListenPacketBound opens a UDP socket restricted by b.
func ListenPacketBound(network, addr string, b Binding) (net.PacketConn, error) {
	c, err := boundConfig(b.Interface).ListenPacket(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	u, ok := c.(*net.UDPConn)
	if !ok {
		_ = c.Close()
		return nil, net.UnknownNetworkError(network)
	}
	return &filterPacketConn{PacketConn: u, u: u, f: b.filter()}, nil
}

// closingListener keeps track of the connections it accepted, whoever uses them later (http.Server gives up
// connections taken over by a WebSocket), so that Close can end them all.
type closingListener struct {
	net.Listener

	mu     sync.Mutex
	closed bool
	conns  map[*closingConn]struct{}
}

func (l *closingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	cc := &closingConn{Conn: c, l: l}
	l.mu.Lock()
	closed := l.closed
	if !closed {
		l.conns[cc] = struct{}{}
	}
	l.mu.Unlock()
	if closed { // accepted just before Close
		_ = c.Close()
		return nil, net.ErrClosed
	}
	return cc, nil
}

func (l *closingListener) Close() error {
	err := l.Listener.Close()
	l.mu.Lock()
	l.closed = true
	conns := l.conns
	l.conns = map[*closingConn]struct{}{}
	l.mu.Unlock()
	for c := range conns {
		_ = c.Conn.Close()
	}
	return err
}

type closingConn struct {
	net.Conn
	l *closingListener
}

func (c *closingConn) Close() error {
	c.l.mu.Lock()
	delete(c.l.conns, c)
	c.l.mu.Unlock()
	return c.Conn.Close()
}
