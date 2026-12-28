//go:build linux

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/grants"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell/shelltest"
	"github.com/jyz002xyz/y2-remote/ipc"
)

type termGateway struct {
	*Server
	t      *testing.T
	dir    string
	origin string
	key    *shelltest.Passkey
	svc    *shell.Service
}

var termSetup sync.Mutex

// startTermGateway runs a whole gateway on loopback and, with on, the service for terminals next to it.
func startTermGateway(t *testing.T, on bool) *termGateway {
	t.Helper()
	termSetup.Lock() // creating a socket changes the umask of the process for a moment
	defer termSetup.Unlock()
	dir, err := os.MkdirTemp("", "y2") // a short path, for the sockets
	if err != nil {
		t.Fatal(err)
	}
	port := freePort(t)
	g := &termGateway{t: t, dir: dir, origin: fmt.Sprintf("http://localhost:%d", port)}
	creds := filepath.Join(dir, "cred")
	store, err := auth.OpenStore(creds, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	g.key = shelltest.NewPasskey(t, store, "localhost", g.origin, "phone")
	f, err := grants.Load(creds, "localhost")
	if err == nil {
		err = f.Set(creds, g.key.EncodedID(), g.key.Public, grants.Shell, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Listen: fmt.Sprintf("127.0.0.1:%d", port), ICEPort: freePort(t), RPID: "localhost", CredDir: creds,
		AuditPath: filepath.Join(dir, "state", "audit.log"), Socket: filepath.Join(dir, "h.sock"), AdminSocket: filepath.Join(dir, "a.sock"), WebDir: "../../../web"}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	if on {
		cfg.ShellSocket = filepath.Join(dir, "r", "s.sock")
		g.svc, err = shell.NewService(shell.Config{RPID: "localhost", Origins: []string{g.origin}, CredDir: creds, Starter: &shelltest.Echo{},
			Lock: func(context.Context) shell.LockState { return shell.LockOff }, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		l, err := ipc.ListenSameUser(cfg.ShellSocket)
		if err != nil {
			t.Fatal(err)
		}
		go func() { served <- g.svc.Serve(ctx, l) }()
	} else {
		served <- nil
	}
	if g.Server, err = New(cfg, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- g.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		for _, c := range []chan error{done, served} {
			if err := <-c; err != nil {
				t.Error(err)
			}
		}
		_ = os.RemoveAll(dir)
	})
	g.wait("the gateway listens", func() bool {
		c, err := net.Dial("tcp4", cfg.Listen)
		if err == nil {
			_ = c.Close()
		}
		return err == nil && g.engine.Load() != nil
	})
	return g
}

func (g *termGateway) wait(what string, f func() bool) {
	g.t.Helper()
	for end := time.Now().Add(15 * time.Second); !f(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("not in time: %s", what)
		}
	}
}

func (g *termGateway) audit() string {
	b, _ := os.ReadFile(filepath.Join(g.dir, "state", "audit.log"))
	return string(b)
}

// termClient is a page with an open connection and a channel for a terminal.
type termClient struct {
	g      *termGateway
	sid    string
	dc     *webrtc.DataChannel
	text   chan termReply
	data   chan string
	closed chan struct{}
	opened chan struct{}
}

func (g *termGateway) connect() *termClient {
	g.t.Helper()
	ck := loginAs(g.t, g.Server, string(g.key.ID), false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	g.t.Cleanup(cancel)
	h := http.Header{"Origin": {g.origin}, "Cookie": {ck.Name + "=" + ck.Value}}
	ws, _, err := websocket.Dial(ctx, strings.Replace(g.origin, "http", "ws", 1)+"/ws", &websocket.DialOptions{HTTPHeader: h, Subprotocols: wsProtocols(ck)})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = ws.CloseNow() })

	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	se.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		g.t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se), webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		g.t.Fatal(err)
	}
	g.t.Cleanup(func() { _ = pc.Close() })
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		g.t.Fatal(err)
	}
	if _, err := pc.CreateDataChannel("control", nil); err != nil {
		g.t.Fatal(err)
	}
	c := &termClient{g: g, sid: ck.Value, text: make(chan termReply, 100), data: make(chan string, 1000), closed: make(chan struct{}), opened: make(chan struct{})}
	if c.dc, err = pc.CreateDataChannel("terminal", nil); err != nil {
		g.t.Fatal(err)
	}
	c.dc.OnOpen(func() { close(c.opened) })
	c.dc.OnClose(func() { close(c.closed) })
	c.dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if !m.IsString {
			c.data <- string(m.Data)
			return
		}
		var r termReply
		if err := json.Unmarshal(m.Data, &r); err != nil {
			g.t.Error(err)
		}
		c.text <- r
	})
	gathered := webrtc.GatheringCompletePromise(pc)
	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		g.t.Fatal(err)
	}
	<-gathered
	if err := wsjson.Write(ctx, ws, signalMsg{Type: "offer", SDP: pc.LocalDescription().SDP}); err != nil {
		g.t.Fatal(err)
	}
	var early []webrtc.ICECandidateInit
	for answered := false; !answered; {
		var m signalMsg
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			g.t.Fatal(err)
		}
		switch m.Type {
		case "answer":
			if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP}); err != nil {
				g.t.Fatal(err)
			}
			answered = true
		case "candidate":
			early = append(early, *m.Candidate)
		case "error":
			g.t.Fatal(m.Message)
		}
	}
	for _, e := range early {
		_ = pc.AddICECandidate(e)
	}
	go func() {
		for {
			var m signalMsg
			if wsjson.Read(context.Background(), ws, &m) != nil {
				return
			}
			if m.Type == "candidate" {
				_ = pc.AddICECandidate(*m.Candidate)
			}
		}
	}()
	select {
	case <-c.opened:
	case <-time.After(15 * time.Second):
		g.t.Fatal("the channel did not open")
	}
	return c
}

func (c *termClient) send(v any) {
	c.g.t.Helper()
	b, err := json.Marshal(v)
	if err == nil {
		err = c.dc.SendText(string(b))
	}
	if err != nil {
		c.g.t.Fatal(err)
	}
}

func (c *termClient) next() termReply {
	c.g.t.Helper()
	select {
	case r := <-c.text:
		return r
	case <-time.After(10 * time.Second):
		c.g.t.Fatal("no message about the terminal")
		return termReply{}
	}
}

func (c *termClient) open() {
	c.g.t.Helper()
	c.send(map[string]any{"type": "begin"})
	r := c.next()
	if r.Type != "challenge" {
		c.g.t.Fatalf("%+v", r)
	}
	c.send(map[string]any{"type": "open", "assertion": c.g.key.Answer(c.g.t, r.Options), "cols": 80, "rows": 24})
	if r := c.next(); r.Type != "opened" || !r.Keeps {
		c.g.t.Fatalf("%+v", r)
	}
}

func (c *termClient) echo(s string) {
	c.g.t.Helper()
	if err := c.dc.Send([]byte(s)); err != nil {
		c.g.t.Fatal(err)
	}
	select {
	case got := <-c.data:
		if got != s {
			c.g.t.Fatalf("got %q", got)
		}
	case <-time.After(10 * time.Second):
		c.g.t.Fatal("nothing came back")
	}
}

func TestTerminal(t *testing.T) {
	t.Parallel()
	g := startTermGateway(t, true)
	c := g.connect()
	if err := c.dc.Send([]byte("typed too early")); err != nil {
		t.Fatal(err)
	}
	c.open()
	c.echo("secret words")
	c.send(map[string]any{"type": "resize", "cols": 100, "rows": 30})
	c.send(map[string]any{"type": "close"})
	if r := c.next(); r.Type != "ended" {
		t.Fatalf("%+v", r)
	}
	c.open() // again on the same channel
	c.echo("more")

	// Closed on the host
	g.svc.CloseAll(shell.EndHost)
	if r := c.next(); r.Type != "ended" || r.Code != shell.EndHost {
		t.Fatalf("%+v", r)
	}

	// Sharing stopped on the host: whoever pressed it wants nobody in
	c.open()
	g.onHelperControl(&ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
	if r := c.next(); r.Type != "ended" || r.Code != termStopped {
		t.Fatalf("%+v", r)
	}
	c.send(map[string]any{"type": "begin"})
	if r := c.next(); r.Type != "error" || r.Code != termStopped {
		t.Fatalf("%+v", r)
	}
	g.setStopped("")

	// Stopped just when it is opened, and closeTerminals did not see it yet: it is closed at once
	c.send(map[string]any{"type": "begin"})
	r := c.next()
	g.setStopped(ipc.CaptureClosedExternal)
	c.send(map[string]any{"type": "open", "assertion": g.key.Answer(t, r.Options), "cols": 80, "rows": 24})
	for r = c.next(); r.Type == "opened"; r = c.next() {
	}
	if r.Code != termStopped {
		t.Fatalf("%+v", r)
	}
	g.setStopped("")

	a := g.audit()
	for _, want := range []string{`"shell_opened"`, `"shell_resumed"`, `"shell_closed"`, `"shell_refused"`, `"closed_on_host"`, `"stopped"`} {
		if !strings.Contains(a, want) {
			t.Errorf("no %s in the audit log", want)
		}
	}
	for _, bad := range []string{"secret", "typed", "more"} {
		if strings.Contains(a, bad) {
			t.Errorf("%q is in the audit log", bad)
		}
	}
}

func openTerminals(t *testing.T, g *termGateway) int {
	t.Helper()
	r, err := shell.Call(g.cfg.ShellSocket, shell.Request{Cmd: "status"})
	if err != nil {
		t.Fatal(err)
	}
	return r.Open
}

// Whatever ends the connection ends the terminal at once
func TestTerminalEndsWithConnection(t *testing.T) {
	for name, end := range map[string]func(c *termClient){
		"logout":         func(c *termClient) { c.g.Server.auth.Sessions.Revoke(c.sid) },
		"replaced":       func(c *termClient) { c.g.connect() },
		"channel closed": func(c *termClient) { _ = c.dc.Close() },
		"nonsense":       func(c *termClient) { c.send(map[string]any{"type": "open", "more": 1}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := startTermGateway(t, true)
			c := g.connect()
			c.open()
			if n := openTerminals(t, g); n != 1 {
				t.Fatalf("%d terminals", n)
			}
			end(c)
			g.wait("the terminal ends", func() bool { return openTerminals(t, g) == 0 })
		})
	}
}

// The gateway cannot open a terminal by itself: it has no way around the challenge of the service
func TestTerminalNeedsAnswer(t *testing.T) {
	t.Parallel()
	g := startTermGateway(t, true)
	c := g.connect()
	for range 50 {
		c.send(map[string]any{"type": "open", "assertion": map[string]any{}, "cols": 80, "rows": 24})
		if r := c.next(); r.Type != "error" || r.Code != shell.ErrVerify {
			t.Fatalf("%+v", r)
		}
	}
	if strings.Contains(g.audit(), "shell_refused") {
		t.Error("a page can fill the audit log")
	}
	c.send(map[string]any{"type": "begin"})
	r := c.next()
	wrong := *g.key
	wrong.Origin = "http://localhost:1"
	c.send(map[string]any{"type": "open", "assertion": wrong.Answer(t, r.Options), "cols": 80, "rows": 24})
	if r := c.next(); r.Type != "error" || r.Code != shell.ErrVerify {
		t.Fatalf("%+v", r)
	}
	if n := openTerminals(t, g); n != 0 {
		t.Fatalf("%d terminals", n)
	}
	// Asking again and again is slowed down
	limited := false
	for range 10 {
		c.send(map[string]any{"type": "begin"})
		limited = c.next().Code == shell.ErrTooMany || limited
	}
	if !limited {
		t.Error("challenges are not limited")
	}
}

// However often terminals are refused, and on however many connections, the older events stay in the audit log
func TestTerminalRefusedLog(t *testing.T) {
	t.Parallel()
	var r refusals
	var reports []int
	report := func(n int) { reports = append(reports, n) }
	written := 0
	for range 5000 {
		if r.allow(report) {
			written++
		}
	}
	if written < termRefusedBurst || written > termRefusedBurst+2 {
		t.Errorf("%d lines", written)
	}
	r.flush(report)
	r.flush(report)
	if len(reports) != 1 || reports[0] != 5000-written {
		t.Errorf("omitted: %v", reports)
	}

	g := startTermGateway(t, true)
	c := g.connect()
	for range termRefusedBurst {
		g.termRefused.allow(func(int) {})
	}
	g.setStopped(ipc.CaptureClosedExternal)
	c.send(map[string]any{"type": "begin"})
	if r := c.next(); r.Code != termStopped {
		t.Fatalf("%+v", r)
	}
	if strings.Contains(g.audit(), "shell_refused") {
		t.Error("written although there were many")
	}
}

// The service is not running
func TestTerminalUnavailable(t *testing.T) {
	t.Parallel()
	g := startTermGateway(t, true)
	if err := os.Remove(g.cfg.ShellSocket); err != nil {
		t.Fatal(err)
	}
	c := g.connect()
	c.send(map[string]any{"type": "begin"})
	if r := c.next(); r.Code != shell.ErrUnavailable {
		t.Fatalf("%+v", r)
	}
}

// The files of the terminal need a login, and are there only with shell = true
func TestTerminalFiles(t *testing.T) {
	for _, on := range []bool{false, true} {
		cfg := base()
		if on {
			cfg.ShellSocket = "/nonexistent/shell.sock"
		}
		s := newTestServer(t, cfg)
		h, c := s.Handler(), login(t, s)
		for p, f := range terminalFiles {
			name := filepath.Join(s.cfg.WebDir, f)
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte("FILE:"+f), 0o644); err != nil {
				t.Fatal(err)
			}
			out, in := http.StatusNotFound, http.StatusNotFound
			if on {
				out, in = http.StatusUnauthorized, http.StatusOK
			}
			if rec := get(h, "localhost:8443", p, nil); rec.Code != out {
				t.Errorf("%s without a login (shell=%v): %d, want %d", p, on, rec.Code, out)
			}
			if rec := get(h, "localhost:8443", p, c); rec.Code != in {
				t.Errorf("%s (shell=%v): %d, want %d", p, on, rec.Code, in)
			}
		}
		// No looser policy for the terminal: xterm.js works with this one (web/terminal.js, strictDocument)
		if p := get(h, "localhost:8443", "/", c).Header().Get("Content-Security-Policy"); strings.Contains(p, "unsafe") || !strings.HasPrefix(p, "default-src 'self';") {
			t.Errorf("the policy (shell=%v): %s", on, p)
		}
	}
}

// Without shell = true, the channel is refused like any unknown one, and the page is not told about terminals
func TestTerminalOff(t *testing.T) {
	t.Parallel()
	g := startTermGateway(t, false)
	c := g.connect()
	select {
	case <-c.closed:
	case <-time.After(10 * time.Second):
		t.Fatal("the channel stays open")
	}
	if _, there := g.sessionExtra(true)["shell"]; there {
		t.Error("the page is told about terminals")
	}
	if strings.Contains(g.audit(), "shell") {
		t.Error("something about terminals in the audit log")
	}
	on := startTermGateway(t, true)
	if on.sessionExtra(false)["shell"] != true {
		t.Error("the page is not told about terminals")
	}
}
