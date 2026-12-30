package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
)

// TailscaleHost is the word that -listen (tailscale:<port>) and -ice-ip take instead of this machine's Tailscale address.
const TailscaleHost = "tailscale"

// planBoth fills in p for also-listen = network: listening on the Tailscale address and on an allowed network. The
// Tailscale address may not be known yet (listen = tailscale:<port>); ListenIP is nil then.
func (p *Plan) planBoth(cfg Config, nw AllowedNetwork) error {
	if cfg.AlsoListen != NetworkHost {
		return fmt.Errorf("also-listen can only be network (given: %q)", cfg.AlsoListen)
	}
	host, _, err := net.SplitHostPort(cfg.Listen)
	switch {
	case err != nil || (host != TailscaleHost && !isTailnet(p.ListenIP)):
		return errors.New("also-listen = network requires listen on Tailscale (listen = tailscale:<port>, or this computer's Tailscale address)")
	case nw == nil:
		return errors.New("also-listen = network requires allow-network (for example: allow-network = 192.168.1.0/24 nm:<uuid>; see y2-remote-gateway networks)")
	case cfg.ICEIP != "" && cfg.ICEIP != host:
		return errors.New("with also-listen = network, leave out ice-ip (each network uses its own address)")
	case netutil.OverlapsTailnet(nw.Range()):
		return errors.New("with also-listen = network, allow-network must be another network than Tailscale")
	}
	p.Network, p.Tailnet = nw, true
	return nil
}

// tailPort listens on the Tailscale address while the gateway also listens on an allowed network (network.go). The two
// share nothing that could close one because of the other: here no check that fails closes anything. In doubt the port
// stays open, because it is what lets the owner in when the check of the other network fails. It is closed when the
// address is seen in another network now, whose devices would reach it: while Tailscale is stopped, the network that
// this machine is connected to can hand out the same address.
type tailPort struct {
	addr     func() (net.IP, error) // this machine's Tailscale address, checked
	present  func(net.IP) bool      // whether this machine has the address
	foreign  func(net.IP) string    // the interface that has it, if that is not Tailscale's
	interval time.Duration          // between tries to listen
	recheck  time.Duration          // between looks at the address
	limit    *connLimit             // of its own, so that devices on the other network cannot use up the connections

	mu     sync.Mutex
	reason string // why it is not listening; "open" while it is
}

const (
	tailPortInterval = 3 * time.Second
	tailPortRecheck  = 10 * time.Second
)

func (s *Server) newTailPort() *tailPort {
	return &tailPort{addr: s.cfg.TailnetAddr, present: HasAddr, interval: tailPortInterval, recheck: tailPortRecheck, reason: "not_checked",
		foreign: func(ip net.IP) string {
			ifs, _ := SystemInterfaces() // without the list nothing is certain
			return ForeignHolder(ip, ifs)
		},
		limit: newConnLimit(maxConns, maxConnsPerSource, s.log)}
}

// serveNetworks listens on the allowed network while that is there and, with also-listen, on Tailscale, until ctx is
// done. serve returns a function that serves a listener with a limit of connections; limit is the one for the network.
func (s *Server) serveNetworks(ctx context.Context, serve func(*connLimit) func(net.Listener) error, limit *connLimit) {
	s.gate.serve = serve(limit)
	var wg sync.WaitGroup
	wg.Go(func() { s.gate.run(ctx) })
	if s.tail != nil {
		wg.Go(func() { s.runTailPort(ctx, serve(s.tail.limit)) })
	}
	wg.Wait()
}

// HasAddr reports whether an interface of this machine has the address (true if that cannot be found out).
func HasAddr(ip net.IP) bool {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

func (t *tailPort) status() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reason
}

// set notes the state and reports whether it changed.
func (t *tailPort) set(reason string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := t.reason != reason
	t.reason = reason
	return changed
}

// runTailPort keeps the port open until ctx is done.
func (s *Server) runTailPort(ctx context.Context, serve func(net.Listener) error) {
	t, conflict := s.tail, false
	for ctx.Err() == nil {
		reason, err := s.tailOnce(ctx, serve)
		if ctx.Err() != nil || errors.Is(err, http.ErrServerClosed) {
			return
		}
		if t.set(reason) {
			s.log.Warn("not listening on Tailscale; trying again", "reason", reason, "err", err)
		}
		if in := netutil.IsAddrInUse(err); in != conflict {
			if conflict = in; in {
				s.audit.Write("listen_conflict", map[string]any{"addr": addrOf(err)})
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(t.interval):
		}
	}
}

// tailOnce listens until that ends by itself, and returns why.
func (s *Server) tailOnce(ctx context.Context, serve func(net.Listener) error) (reason string, err error) {
	t := s.tail
	ip, err := t.addr()
	if err != nil {
		return "no_tailscale_address", err
	}
	network := "tcp4"
	if ip.To4() == nil {
		network = "tcp6"
	}
	l, err := netutil.Listen(network, net.JoinHostPort(ip.String(), strconv.Itoa(s.plan.ListenPort)))
	if err != nil {
		return "cannot_listen", err
	}
	moved := make(chan string, 1)
	l = netutil.CloseWithConns(&ownedListener{Listener: l, moved: moved, foreign: func() string { return t.foreign(ip) }})
	e, err := rtc.NewEngine(ip, s.cfg.ICEPort)
	if err != nil {
		_ = l.Close()
		return "cannot_listen", err
	}
	s.engine.Store(e)
	t.set("open")
	s.log.Info("listening on Tailscale", "listen", l.Addr().String(), "ice", e.Addr())
	s.audit.Write("tailscale_open", map[string]any{"addr": ip.String()})
	defer func() {
		if ctx.Err() != nil {
			return // shutdown closes the port and the engine after telling the client
		}
		cur := s.endSessionOn(&s.engine, e, "listener_closed")
		_ = l.Close()
		e.Close()
		if cur != nil {
			cur.cancel()
			go cur.halt()
		}
		s.audit.Write("tailscale_closed", map[string]any{"reason": reason})
	}()
	served := make(chan error, 1)
	go func() { served <- serve(l) }()
	tick := time.NewTicker(t.recheck)
	defer tick.Stop()
	notOurs := func(in string) (string, error) {
		return "not_tailscale", fmt.Errorf("the address %s now belongs to the network interface %s, which is not Tailscale's", ip, in)
	}
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-served:
			return "listener_failed", err
		case in := <-moved:
			return notOurs(in)
		case <-tick.C:
			if in := t.foreign(ip); in != "" {
				return notOurs(in)
			}
			// Only a new address that is certain, while the old one is gone, is a reason to listen anew
			if !t.present(ip) {
				if now, err := t.addr(); err == nil && !now.Equal(ip) && t.present(now) {
					return "address_changed", nil
				}
			}
		}
	}
}

// ownedListener looks at the address for every connection, before anything is answered: the look every tailPortRecheck
// alone would let the devices of another network reach the login page until then. (Binding the socket to Tailscale's
// interface would shut out this machine itself, whose browser may use the address, too.)
type ownedListener struct {
	net.Listener
	foreign func() string
	moved   chan<- string // told once, so that the port is closed
}

func (l *ownedListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		in := l.foreign()
		if in == "" {
			return c, nil
		}
		_ = c.Close()
		select {
		case l.moved <- in:
		default:
		}
	}
}

// networkEngine is where the engine of the allowed network is kept.
func (s *Server) networkEngine() *enginePointer {
	if s.plan.Tailnet {
		return &s.lanEngine
	}
	return &s.engine
}

// engineFor returns the engine for a session: when listening on two networks, the one on the address that the client's
// WebSocket came in on (nil if that is closed now).
func (s *Server) engineFor(ss *session) *rtc.Engine {
	if !s.plan.Tailnet {
		return s.engine.Load()
	}
	for _, e := range s.engines() {
		if onAddr(e, ss.local) {
			return e
		}
	}
	return nil
}

// engines returns the engines that are open now, of both networks.
func (s *Server) engines() (es []*rtc.Engine) {
	for _, p := range []*enginePointer{&s.engine, &s.lanEngine} {
		if e := p.Load(); e != nil {
			es = append(es, e)
		}
	}
	return es
}

func onAddr(e *rtc.Engine, local netip.Addr) bool {
	a, err := netip.ParseAddrPort(e.Addr())
	return err == nil && a.Addr().Unmap() == local
}

// localAddr is the address of this machine that a request came in on.
func localAddr(r *http.Request) netip.Addr {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if ap, err := netip.ParseAddrPort(a.String()); err == nil {
			return ap.Addr().Unmap().WithZone("")
		}
	}
	return netip.Addr{}
}

// endSessionOn takes the engine e away and marks the current session as ended if it came in on the same network. It
// returns that session. The sockets must be closed after this, or the session would record their failure.
func (s *Server) endSessionOn(p *enginePointer, e *rtc.Engine, reason string) *session {
	p.CompareAndSwap(e, nil)
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil || (s.plan.Tailnet && !onAddr(e, cur.local)) {
		return nil
	}
	cur.end(reason)
	return cur
}

// splitPort returns the port of tailscale:<port>.
func splitPort(listen string) (int, bool) {
	ps, ok := strings.CutPrefix(listen, TailscaleHost+":")
	if !ok {
		return 0, false
	}
	port, err := strconv.Atoi(ps)
	return port, err == nil && port >= 1 && port <= 65535
}
