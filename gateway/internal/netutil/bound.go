package netutil

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Binding ties a socket to one network: only packets that arrive on the interface, from peers in the range, get in.
// Packets from this machine to its own address count as arriving on the interface that has the address, so peers with
// an address of this machine are refused too.
type Binding struct {
	Interface int // index
	Peers     netip.Prefix
	// Valid, if set, is asked about every connection and every packet that comes in; while it is false they are
	// dropped. It must not wait for anything
	Valid func() bool
}

func (b Binding) filter() *peerFilter {
	own := &ownAddrs{list: net.InterfaceAddrs}
	return &peerFilter{allow: func(a netip.Addr) bool { return b.Peers.Contains(a) && !own.has(a) }, valid: b.Valid,
		msg: "ignoring traffic from this machine or from an address outside the allowed network"}
}

var errNoInterface = errors.New("no interface to bind to") // index 0 would mean every interface

// ownAddrs knows the addresses of this machine, as of at most ownAddrsAge ago.
type ownAddrs struct {
	list func() ([]net.Addr, error)

	mu  sync.Mutex
	at  time.Time
	all map[netip.Addr]struct{} // nil if unknown
}

const ownAddrsAge = time.Second

// has reports whether a may be an address of this machine.
func (o *ownAddrs) has(a netip.Addr) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at.IsZero() || time.Since(o.at) > ownAddrsAge {
		o.at, o.all = time.Now(), nil
		if as, err := o.list(); err == nil {
			o.all = map[netip.Addr]struct{}{}
			for _, x := range as {
				if n, ok := x.(*net.IPNet); ok {
					if ip, ok := netip.AddrFromSlice(n.IP); ok {
						o.all[ip.Unmap()] = struct{}{}
					}
				}
			}
		}
	}
	if o.all == nil {
		return true
	}
	_, ok := o.all[a]
	return ok
}

// DialPacketOn opens a UDP socket to addr through an interface only.
func DialPacketOn(index int, addr string) (net.Conn, error) {
	return (&net.Dialer{Control: boundConfig(index).Control}).Dial("udp", addr)
}

// ListenBound opens a TCP listener restricted by b. Closing it also closes every connection it accepted.
func ListenBound(network, addr string, b Binding) (net.Listener, error) {
	if b.Interface <= 0 {
		return nil, errNoInterface
	}
	l, err := boundConfig(b.Interface).Listen(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	return CloseWithConns(&filterListener{Listener: l, f: b.filter()}), nil
}

// CloseWithConns returns l so that closing it also closes every connection it accepted.
func CloseWithConns(l net.Listener) net.Listener {
	return &closingListener{Listener: l, conns: map[*closingConn]struct{}{}}
}

// ListenPacketBound opens a UDP socket restricted by b.
func ListenPacketBound(network, addr string, b Binding) (net.PacketConn, error) {
	if b.Interface <= 0 {
		return nil, errNoInterface
	}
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
