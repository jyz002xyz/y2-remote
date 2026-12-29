package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lannet"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// NetworkHost is the word that -listen (network:<port>) and -ice-ip (network) take instead of an address to use the
// VPN network given by -allow-network.
const NetworkHost = "network"

// NetworkListenPort returns the port if listen is network:<port>.
func NetworkListenPort(listen string) (port int, ok bool, err error) {
	ps, ok := strings.CutPrefix(listen, NetworkHost+":")
	if !ok {
		return 0, false, nil
	}
	port, err = strconv.Atoi(ps)
	if err != nil || port < 1 || port > 65535 {
		return 0, true, fmt.Errorf("invalid port number %q", ps)
	}
	return port, true, nil
}

// CheckOS refuses what cannot work on this operating system. The gateway would otherwise run and never listen.
func (p *Plan) CheckOS(goos string) error {
	if p.Network != nil && goos != "linux" {
		return errors.New("listen = network:<port> (a VPN or LAN of your own) is implemented on Linux only; use loopback or Tailscale")
	}
	return nil
}

// AllowedNetwork is a parsed allow-network value: a VPN (vpnnet) or a LAN (lannet).
type AllowedNetwork interface {
	String() string
	Range() netip.Prefix
	// Check returns where to listen if the network is certainly there, otherwise a vpnnet.Reason
	Check() (vpnnet.State, error)
	// Watch calls changed when a new check is worthwhile, until ctx is done. With ok = false changes cannot be seen
	Watch(ctx context.Context, changed func(ok bool))
}

// ParseAllowNetwork checks the -allow-network values (nil if there is none).
func ParseAllowNetwork(vals []string) (AllowedNetwork, error) {
	switch len(vals) {
	case 0:
		return nil, nil
	case 1:
		if f := strings.Fields(vals[0]); len(f) != 2 || !strings.HasPrefix(f[1], "if:") {
			n, err := lannet.Parse(vals[0])
			if err != nil {
				return nil, err // not n: a nil pointer in the interface would not be nil
			}
			return n, nil
		}
		n, err := vpnnet.Parse(vals[0])
		if err != nil {
			return nil, err
		}
		return n, nil
	}
	return nil, errors.New("only one allow-network can be given")
}

const (
	networkMinGap   = 50 * time.Millisecond // between checks, however many changes are reported
	networkInterval = 2 * time.Second       // between checks
	networkMaxAge   = 10 * time.Second      // the network is closed when the last successful check is older than this

	cannotListenEvery = 10 * time.Minute // between log lines while the port is in use
)

// networkGate opens the sockets while the allowed network is known to be present, and closes them, with everything
// that came in through them, as soon as it is not. When in doubt it is closed.
//
// The check runs in one goroutine; another one (watch) only looks at how old the last successful check is, so a check
// that hangs closes the network too. When something hangs while mu is held (such as writing a log), watch closes the
// sockets without it.
type networkGate struct {
	check            func() (vpnnet.State, error)
	open             func(vpnnet.State) (closeFn func(reason string), err error)
	listen           func(vpnnet.State) (net.Listener, *rtc.Engine, error) // used by open (openNetwork)
	serve            func(net.Listener) error                              // runs until the listener is closed
	log              *slog.Logger
	interval, maxAge time.Duration
	now              func() time.Time
	watchChanges     func(ctx context.Context, changed func(ok bool)) // nil in some tests: only the interval
	slept            func() time.Duration                             // netutil.Slept

	watching atomic.Bool  // changes are being reported
	sleptAt  atomic.Int64 // slept() when the last good check began

	confirmed atomic.Pointer[time.Time] // when the last good check began
	sockets   atomic.Pointer[func()]    // closes just the sockets (nil if there are none)
	killed    atomic.Bool               // that was done; the next check closes the rest and opens them again

	mu        sync.Mutex
	stopped   bool
	closeFn   func(reason string) // nil while closed
	state     vpnnet.State
	reason    string    // why it is closed
	complaint time.Time // last log line about not being able to listen
}

// age is the time since t, counting the time the computer was asleep: the monotonic clock may stop then, and the wall
// clock may be set back.
func age(now, t time.Time) time.Duration {
	return max(now.Sub(t), now.Round(0).Sub(t.Round(0)))
}

// awake tells whether the computer has not slept since the last good check began. The sockets ask it about everything
// that comes in, so that nothing gets in on the network where the computer wakes up before that network was checked.
func (g *networkGate) awake() bool {
	return g.slept()-time.Duration(g.sleptAt.Load()) <= netutil.SleptMargin
}

func (g *networkGate) closeIfSlept() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closeFn != nil && !g.stopped && !g.awake() {
		g.closeLocked("slept")
	}
}

// run checks the network at the interval, and at once when a change is reported, until ctx is done.
func (g *networkGate) run(ctx context.Context) {
	changed := make(chan struct{}, 1)
	if g.watchChanges == nil {
		g.watching.Store(true)
	} else {
		go g.watchChanges(ctx, func(ok bool) {
			g.watching.Store(ok)
			select {
			case changed <- struct{}{}:
			default:
			}
		})
	}
	go g.watch(ctx)
	t := time.NewTicker(g.interval)
	defer t.Stop()
	for ctx.Err() == nil {
		g.closeIfSlept()
		started, slept := g.now(), g.slept()
		var st vpnnet.State
		err := errors.New("not_watched")
		if g.watching.Load() {
			st, err = g.check()
		}
		if err == nil && g.slept()-slept > netutil.SleptMargin {
			err = errors.New("slept")
		}
		if err == nil {
			g.sleptAt.Store(int64(slept))
		}
		g.update(started, st, err)
		select {
		case <-ctx.Done():
		case <-t.C:
			continue
		case <-time.After(networkMinGap):
			select {
			case <-ctx.Done():
			case <-t.C:
			case <-changed:
			}
		}
	}
}

// stop leaves the network as it is from now on, without waiting for a running check. Shutdown closes the sockets
// after telling the client.
func (g *networkGate) stop() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
}

func (g *networkGate) watch(ctx context.Context) {
	t := time.NewTicker(g.maxAge / 10)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			at := g.confirmed.Load()
			if at == nil {
				continue
			}
			reason := "slept"
			if g.awake() {
				if reason = "check_overdue"; age(g.now(), *at) <= g.maxAge {
					continue
				}
			}
			if !g.mu.TryLock() {
				if fn := g.sockets.Swap(nil); fn != nil {
					g.killed.Store(true)
					(*fn)()
				}
				continue
			}
			if g.closeFn != nil && !g.stopped {
				g.closeLocked(reason)
			}
			g.mu.Unlock()
		}
	}
}

// update applies the result of a check that began at started.
func (g *networkGate) update(started time.Time, st vpnnet.State, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	if err == nil && age(g.now(), started) > g.maxAge {
		err = errors.New("check_overdue") // it tells how things were, not how they are
	}
	if err != nil {
		g.closeLocked(err.Error())
		return
	}
	if g.closeFn != nil {
		switch {
		case g.killed.Load():
			g.closeLocked("check_overdue")
		case st == g.state:
			g.confirmed.Store(&started)
			return
		default:
			g.closeLocked("address_changed")
		}
	}
	g.confirmed.Store(&started)
	g.killed.Store(false)
	fn, err := g.open(st)
	if err != nil {
		// Such as an address that is not ready yet, or a port in use. Tried again at the next check
		if msg := "cannot_listen"; g.reason != msg || age(g.now(), g.complaint) > cannotListenEvery {
			g.reason, g.complaint = msg, g.now()
			g.log.Error("cannot listen on the allowed network; trying again", "err", err)
		}
		return
	}
	g.closeFn, g.state, g.reason = fn, st, ""
}

// closeLocked closes the network if it is open, and notes why (call with g.mu held).
func (g *networkGate) closeLocked(reason string) {
	fn := g.closeFn
	g.closeFn = nil
	if fn != nil {
		fn(reason)
		g.sockets.Store(nil)
	}
	if g.reason != reason {
		g.reason = reason
		if fn == nil {
			g.log.Info("waiting for the allowed network", "reason", reason)
		}
	}
}

// failed closes the network because its listener stopped working; the next check opens it again.
func (g *networkGate) failed(st vpnnet.State) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.stopped && g.closeFn != nil && g.state == st {
		g.closeLocked("listener_failed")
	}
}

// status returns "open", or why the network is closed.
func (g *networkGate) status() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closeFn != nil {
		return "open"
	}
	if g.reason == "" {
		return "not_checked"
	}
	return g.reason
}

// newNetworkGate returns the gate for the plan's network. serve must be set before run.
func (s *Server) newNetworkGate() *networkGate {
	g := &networkGate{check: s.plan.Network.Check, watchChanges: s.plan.Network.Watch, log: s.log, interval: networkInterval,
		maxAge: networkMaxAge, now: time.Now, slept: netutil.Slept}
	g.listen = func(st vpnnet.State) (net.Listener, *rtc.Engine, error) { return s.openNetwork(st, g.awake) }
	lines := newNetworkLines()
	conflict := false // recorded since it was last open
	g.open = func(st vpnnet.State) (func(string), error) {
		l, e, err := g.listen(st)
		if err != nil {
			// The ports are free while the network is away, so another program (or user) can take them
			if netutil.IsAddrInUse(err) && !conflict {
				conflict = true
				s.audit.Write("listen_conflict", map[string]any{"addr": addrOf(err)})
			}
			return nil, err
		}
		conflict = false
		closeSockets := func() { _ = l.Close(); e.Close() }
		g.sockets.Store(&closeSockets)
		s.networkEngine().Store(e)
		go func() {
			if err := g.serve(l); err != nil && !errors.Is(err, net.ErrClosed) {
				g.failed(st)
			}
		}()
		record, fields := lines.next()
		if record {
			s.audit.Write("network_open", fields)
			s.log.Info("the allowed network is present; listening on it", "network", s.plan.Network.String(), "listen", l.Addr().String(), "ice", e.Addr())
		}
		return func(reason string) { s.closeNetwork(l, e, reason, record) }, nil
	}
	return g
}

// Limits on the lines about the network opening and closing. On a LAN any device can make it do that over and over
// (false ARP answers), and the audit log keeps a limited size: without a limit the older events would be pushed out.
const (
	networkLogBurst = 20
	networkLogRate  = 1.0 / 60 // per second after that
)

// networkLines decides which openings are recorded, each together with the closing that follows it.
type networkLines struct {
	bucket  *ratelimit.Bucket
	mu      sync.Mutex
	omitted int // openings since the last recorded one
}

func newNetworkLines() *networkLines {
	return &networkLines{bucket: ratelimit.New(networkLogRate, networkLogBurst)}
}

// next reports whether an opening is recorded, and what the record tells about those that were not.
func (n *networkLines) next() (bool, map[string]any) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.bucket.Allow() {
		n.omitted++
		return false, nil
	}
	if n.omitted == 0 {
		return true, nil
	}
	fields := map[string]any{"omitted": n.omitted}
	n.omitted = 0
	return true, fields
}

// addrOf returns the address that could not be listened on.
func addrOf(err error) string {
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Addr != nil {
		return oe.Net + " " + oe.Addr.String()
	}
	return ""
}

func (s *Server) openNetwork(st vpnnet.State, valid func() bool) (net.Listener, *rtc.Engine, error) {
	b := netutil.Binding{Interface: st.Index, Peers: s.plan.Network.Range(), Valid: valid}
	network := "tcp4"
	if st.Addr.Is6() {
		network = "tcp6"
	}
	addr := net.JoinHostPort(st.Addr.String(), strconv.Itoa(s.plan.ListenPort))
	l, err := netutil.ListenBound(network, addr, b)
	if err != nil {
		return nil, nil, err
	}
	e, err := rtc.NewEngineBound(st.Addr.AsSlice(), s.cfg.ICEPort, b)
	if err != nil {
		_ = l.Close()
		return nil, nil, err
	}
	return l, e, nil
}

// closeNetwork closes the listeners, all connections accepted by them, and the screen sharing that used them. Sharing
// over Tailscale goes on if the gateway listens there too. record is whether the opening was recorded (networkLines).
func (s *Server) closeNetwork(l net.Listener, e *rtc.Engine, reason string, record bool) {
	cur := s.endSessionOn(s.networkEngine(), e, "network_closed")
	_ = l.Close()
	e.Close()
	if cur != nil {
		cur.cancel()
		go cur.halt()
	}
	if !record {
		return
	}
	s.audit.Write("network_closed", map[string]any{"reason": reason})
	s.log.Warn("the allowed network cannot be confirmed; stopped listening on it and closed its connections",
		"network", s.plan.Network.String(), "reason", reason)
}
