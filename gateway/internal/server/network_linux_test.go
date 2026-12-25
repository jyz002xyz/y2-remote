package server

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netnstest"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// The sockets on an allowed network: reachable only through its interface and from its range, and closed with every
// connection when the network goes away. A veth pair stands in for the tunnel (the check is replaced).
//
//	this namespace                     peer namespace
//	vpn0 10.8.0.1/24  ---------------  vpn1 10.8.0.2/24, 172.30.0.2
//	lan0 10.9.0.1/24  ---------------  lan1 10.9.0.2/24
func TestNetworkSockets(t *testing.T) {
	if spec := os.Getenv("Y2_TEST_DIAL"); spec != "" {
		dialForTest(t, spec)
		return
	}
	netnstest.Run(t, func(t *testing.T) {
		run := func(l string) { t.Helper(); netnstest.Command(t, l) }
		peer := exec.Command("unshare", "-n", "sleep", "60")
		if err := peer.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = peer.Process.Kill(); _ = peer.Wait() }()
		pid := peer.Process.Pid
		own, _ := os.Readlink("/proc/self/ns/net")
		for i := 0; ; i++ { // until unshare has made the namespace
			if ns, err := os.Readlink(fmt.Sprintf("/proc/%d/ns/net", pid)); err == nil && ns != own {
				break
			}
			if i > 500 {
				t.Fatal("no peer namespace")
			}
			time.Sleep(10 * time.Millisecond)
		}
		in := fmt.Sprintf("nsenter -t %d -n ", pid)
		links := func() {
			t.Helper()
			run(fmt.Sprintf("ip link add vpn0 type veth peer name vpn1 netns %d", pid))
			run("ip addr add 10.8.0.1/24 dev vpn0")
			run("ip link set vpn0 up")
			run(in + "ip addr add 10.8.0.2/24 dev vpn1")
			run(in + "ip addr add 172.30.0.2/32 dev vpn1")
			run(in + "ip link set vpn1 up")
		}
		links()
		run(fmt.Sprintf("ip link add lan0 type veth peer name lan1 netns %d", pid))
		run("ip addr add 10.9.0.1/24 dev lan0")
		run("ip link set lan0 up")
		run("ip route add 172.30.0.2/32 dev vpn0")
		run(in + "ip addr add 10.9.0.2/24 dev lan1")
		run(in + "ip link set lan1 up")

		cfg := Config{Listen: "network:8443", ICEPort: 8444, RPID: ts, AllowHosts: []string{ts}, TLSCert: "c", TLSKey: "k",
			AllowNetwork: []string{"10.8.0.0/24 if:vpn0"}}
		s := newTestServer(t, cfg)
		log := filepath.Join(t.TempDir(), "audit.log")
		var err error
		if s.audit, err = audit.Open(log); err != nil {
			t.Fatal(err)
		}
		defer s.audit.Close()
		s.log = slog.New(slog.DiscardHandler)
		g := s.newNetworkGate()
		s.gate = g
		g.check = func() (vpnnet.State, error) {
			i, err := net.InterfaceByName("vpn0")
			if err != nil {
				return vpnnet.State{}, vpnnet.ReasonMissing
			}
			return vpnnet.State{Index: i.Index, Addr: netip.MustParseAddr("10.8.0.1")}, nil
		}
		g.interval = 100 * time.Millisecond
		// Says hello and then holds the connection, as a WebSocket does
		g.serve = func(l net.Listener) error {
			for {
				c, err := l.Accept()
				if err != nil {
					return err
				}
				_, _ = io.WriteString(c, "hello")
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go g.run(ctx)
		wait := func(want string) {
			t.Helper()
			for i := 0; g.status() != want; i++ {
				if i > 300 {
					t.Fatalf("network is %q, want %q", g.status(), want)
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		wait("open")

		// spec: device, source, port, and hold to keep the connection until it is closed
		dial := func(spec string) *exec.Cmd {
			c := exec.Command("nsenter", "-t", fmt.Sprint(pid), "-n", os.Args[0], "-test.run=^TestNetworkSockets$", "-test.v")
			c.Env = append(os.Environ(), "Y2_TEST_DIAL="+spec)
			return c
		}
		result := func(spec string) string {
			t.Helper()
			out, err := dial(spec).CombinedOutput()
			_, res, ok := strings.Cut(string(out), "RESULT ")
			if err != nil || !ok {
				t.Fatalf("%s: %v %s", spec, err, out)
			}
			res, _, _ = strings.Cut(res, "\n")
			return res
		}
		// The route over the LAN works, so a refusal below comes from the sockets
		probe, err := net.Listen("tcp4", "10.8.0.1:9000")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := probe.Accept()
				if err != nil {
					return
				}
				_, _ = io.WriteString(c, "hello")
			}
		}()
		for _, p := range []string{"all", "lan0"} {
			run("sysctl -qw net.ipv4.conf." + p + ".rp_filter=0")
		}
		run(in + "ip route add 10.8.0.1/32 via 10.9.0.1 dev lan1 metric 5 table 7")
		run(in + "ip rule add from 10.9.0.2 lookup 7")
		if r := result("lan1 10.9.0.2 9000"); r != "hello" {
			t.Fatalf("the LAN route does not reach an ordinary socket: %s", r)
		}
		_ = probe.Close()

		for _, port := range []string{"8443", "8444"} {
			want := "hello"
			if port == "8444" {
				want = "open" // ICE says nothing first
			}
			if r := result("vpn1 10.8.0.2 " + port); r != want {
				t.Errorf("port %s through the network: %s", port, r)
			}
			if r := result("vpn1 172.30.0.2 " + port); r == want {
				t.Errorf("port %s from outside the range: %s", port, r)
			}
			if r := result("lan1 10.9.0.2 " + port); r != "refused" {
				t.Errorf("port %s through another interface: %s", port, r)
			}
		}

		// Linux delivers traffic from this machine to its own address as if it came in through the interface. Only the
		// peers of the network are meant to get in
		run("ip link set lo up")
		for _, port := range []string{"8443", "8444"} {
			c := exec.Command(os.Args[0], "-test.run=^TestNetworkSockets$", "-test.v")
			c.Env = append(os.Environ(), "Y2_TEST_DIAL=- 10.8.0.1 "+port)
			out, err := c.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "RESULT closed") {
				t.Errorf("port %s from this machine: %v %s", port, err, out)
			}
		}

		// UDP is bound to the interface too
		sockets := func() string {
			t.Helper()
			out, err := exec.Command("ss", "-Hantu", "state", "listening", "state", "established", "state", "unconnected").CombinedOutput()
			if err != nil {
				t.Fatalf("ss: %v %s", err, out)
			}
			return string(out)
		}
		if n := strings.Count(sockets(), "10.8.0.1%vpn0:844"); n != 3 {
			t.Errorf("%d sockets bound to the interface, want 3:\n%s", n, sockets())
		}

		// A connection in use ends when the network goes away
		held := dial("vpn1 10.8.0.2 8443 hold")
		var out bytes.Buffer
		held.Stdout, held.Stderr = &out, &out
		if err := held.Start(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		conns, _ := exec.Command("ss", "-Htn", "state", "established", "sport", "=", ":8443").Output()
		if len(bytes.TrimSpace(conns)) == 0 {
			t.Fatal("no connection to end")
		}
		run("ip link del vpn0")
		wait("interface_missing")
		if s.engine.Load() != nil {
			t.Error("ICE is still there")
		}
		// The kernel may still be finishing closed connections; nothing can come in through those
		if left := sockets(); strings.Contains(left, ":844") {
			t.Errorf("sockets left:\n%s", left)
		}
		_ = held.Process.Kill()
		_ = held.Wait()

		// While it is away, another program may take the port. That is recorded, and it listens once the port is free
		squatter, err := net.Listen("tcp4", "0.0.0.0:8443")
		if err != nil {
			t.Fatal(err)
		}
		links()
		wait("cannot_listen")
		time.Sleep(3 * g.interval)
		if b, _ := os.ReadFile(log); strings.Count(string(b), `"listen_conflict"`) != 1 || !strings.Contains(string(b), "10.8.0.1:8443") {
			t.Errorf("audit log: %s", b)
		}
		_ = squatter.Close()
		wait("open")
		if r := result("vpn1 10.8.0.2 8443"); r != "hello" {
			t.Errorf("after it came back: %s", r)
		}
		b, _ := os.ReadFile(log)
		if o, c := strings.Count(string(b), `"network_open"`), strings.Count(string(b), `"network_closed"`); o != 2 || c != 1 {
			t.Errorf("audit log: %s", b)
		}

		// The sockets ask whether the computer slept, about each connection
		run("ip link del vpn0")
		wait("interface_missing")
		cancel()
		links()
		st, err := g.check()
		if err != nil {
			t.Fatal(err)
		}
		var valid atomic.Bool
		valid.Store(true)
		l, e, err := s.openNetwork(st, valid.Load)
		if err != nil {
			t.Fatal(err)
		}
		defer e.Close()
		defer l.Close()
		go func() { _ = g.serve(l) }()
		for port, want := range map[string]string{"8443": "hello", "8444": "open"} {
			valid.Store(true)
			if r := result("vpn1 10.8.0.2 " + port); r != want {
				t.Errorf("port %s: %s", port, r)
			}
			valid.Store(false)
			if r := result("vpn1 10.8.0.2 " + port); r == want {
				t.Errorf("port %s after a sleep: %s", port, r)
			}
		}
	})
}

// dialForTest connects to 10.8.0.1 from the peer namespace and prints how it went.
func dialForTest(t *testing.T, spec string) {
	f := strings.Fields(spec)
	d := net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(f[1])},
		Control: func(_, _ string, c syscall.RawConn) error {
			if f[0] == "-" {
				return nil
			}
			var serr error
			if err := c.Control(func(fd uintptr) { serr = unix.BindToDevice(int(fd), f[0]) }); err != nil {
				return err
			}
			return serr
		}}
	c, err := d.Dial("tcp4", "10.8.0.1:"+f[2])
	if err != nil {
		if strings.Contains(err.Error(), "refused") {
			fmt.Println("RESULT refused")
		} else {
			fmt.Println("RESULT", err)
		}
		return
	}
	defer c.Close()
	wait := time.Second
	if len(f) > 3 {
		wait = 20 * time.Second
	}
	b := make([]byte, 5)
	_ = c.SetReadDeadline(time.Now().Add(wait))
	n, err := io.ReadFull(c, b)
	switch {
	case n == 5:
		if len(f) > 3 {
			_, _ = c.Read(b) // until the other side closes
		}
		fmt.Println("RESULT", string(b))
	case os.IsTimeout(err):
		fmt.Println("RESULT open")
	default:
		fmt.Println("RESULT closed")
	}
}
