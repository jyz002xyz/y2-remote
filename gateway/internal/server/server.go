// Package server handles static file serving, WebSocket signaling and session management.
// Since phase 1a, WebAuthn (passkey) authentication is mandatory (docs/ARCHITECTURE.md).
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/diag"
	gwipc "github.com/jyz002xyz/y2-remote/gateway/internal/ipc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/netutil"
	"github.com/jyz002xyz/y2-remote/gateway/internal/prefs"
	"github.com/jyz002xyz/y2-remote/gateway/internal/ratelimit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Config is the gateway configuration.
type Config struct {
	Listen  string // HTTP/WebSocket listen address (ip:port; loopback or the Tailscale address range)
	ICEPort int    // ICE UDP/TCP port
	ICEIP   string // IP used for ICE (empty means the Listen IP); loopback or the Tailscale address range
	// AllowNetwork is the network to listen on when Listen is network:<port> (one value; internal/vpnnet and
	// internal/lannet)
	AllowNetwork []string
	// AlsoListen is "network" to listen on AllowNetwork next to the Tailscale address (tailport.go). TailnetAddr then
	// returns that address, checked to be Tailscale's (it is asked again and again while there is none)
	AlsoListen  string
	TailnetAddr func() (net.IP, error)
	WebDir      string // directory of the static client
	Socket      string // helper IPC socket
	AdminSocket string // admin socket (issuing enrollment tokens)
	HelperTrust string // HelperTrustNormal (also when empty) or HelperTrustLow
	NoSound     bool   // devices cannot listen to the sound of the host (sound = false)
	ShellSocket string // socket of the service that opens terminals (empty: there are no terminals; shell = true)

	// AllowHosts are Host names (without port) accepted in addition to the listen address (and localhost).
	// In the serve setup, specify the MagicDNS name used by tailscale serve.
	AllowHosts []string

	RPID   string // WebAuthn RP ID (default localhost)
	RPName string // WebAuthn RP display name

	// TLSCert, TLSKey are the certificate and key when the gateway itself listens with TLS (required except on
	// loopback). File updates are detected and reloaded (gateway/internal/tlscert)
	TLSCert, TLSKey string

	CredDir   string // where credentials are stored (empty means the default)
	AuditPath string // audit log (empty means the default)

	// IdleTimeout is how long without client input (including pointer movement) before the connection is closed
	// (0 means never). IdleWarn is how long before closing the client is warned (must be shorter than IdleTimeout).
	// The gateway defaults are 30 minutes and 1 minute
	IdleTimeout, IdleWarn time.Duration
	// HostLayout is the host keyboard layout (us or jp; empty means DefaultHostLayout). The client's key input field
	// uses it to turn characters into keys
	HostLayout string

	// Audit is the audit log (nil means open AuditPath; a log passed in is not closed). Shared with the settings
	// change records
	Audit *audit.Log
	// OnListening is called when listening starts (starts the confirmation wait for a settings change;
	// docs/SETTINGS.md)
	OnListening func()
	// Settings provides the pending-confirmation state and confirm/revert from clients (nil means no pending
	// confirmation)
	Settings SettingsHooks
	// DevSelftest lets the browser client run its built-in selftests (-dev-selftest; development and CI only)
	DevSelftest bool
	// AdminHandler handles admin socket requests other than enroll (reading and writing settings)
	AdminHandler admin.HandlerFunc
}

func isTailnet(ip net.IP) bool { return netutil.IsTailnet(ip) }

func parseIP(s string) net.IP {
	ip := net.ParseIP(s)
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

// ValidateListen checks -listen. Only IP literals in loopback (127.0.0.1, ::1) and the Tailscale address range
// (100.64.0.0/10, fd7a:115c:a1e0::/48) are allowed. 0.0.0.0, ::, host names and any other IP are all rejected.
func ValidateListen(addr string) (net.IP, int, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, 0, fmt.Errorf("cannot parse listen address %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, 0, fmt.Errorf("invalid port number %q", portStr)
	}
	ip := parseIP(host)
	if ip == nil {
		return nil, 0, fmt.Errorf("listen address must be an IP address (given: %q)", host)
	}
	if ip.Equal(net.IPv4(127, 0, 0, 1)) || ip.Equal(net.IPv6loopback) || isTailnet(ip) {
		return ip, port, nil
	}
	return nil, 0, fmt.Errorf("listen address is limited to loopback (127.0.0.1, ::1) or the Tailscale address range (100.64.0.0/10, fd7a:115c:a1e0::/48) (given: %s)", host)
}

// ValidateICEIP checks that the IP used for ICE is loopback or in the Tailscale address range.
func ValidateICEIP(s string) (net.IP, error) {
	ip := parseIP(s)
	if ip == nil {
		return nil, fmt.Errorf("cannot parse as an IP address %q", s)
	}
	if ip.IsLoopback() || isTailnet(ip) {
		return ip, nil
	}
	return nil, fmt.Errorf("ICE IP is limited to loopback or the Tailscale address range (100.64.0.0/10, fd7a:115c:a1e0::/48) (given: %s)", s)
}

// ValidateAllowHost checks the format of an additionally allowed Host name (lowercase FQDN; no port, IP or wildcard).
func ValidateAllowHost(h string) error {
	if err := auth.ValidateDNSName(h, 2); err != nil {
		return fmt.Errorf("invalid allowed Host: %w", err)
	}
	return nil
}

// Plan is the result of validating the configuration (listen, ICE, allowed Hosts, allowed Origins).
type Plan struct {
	ListenIP   net.IP
	ListenPort int
	Network    AllowedNetwork // listen on this network while it is present; ListenIP and ICEIP are nil then
	Tailnet    bool           // with Network: listen on the Tailscale address too (ListenIP, if it is known already)
	Loopback   bool
	TLS        bool
	ICEIP      net.IP
	Origins    []string
	Hosts      map[string]bool // values accepted as the Host header
}

// vpn returns the range of the VPN to listen on (the zero Prefix if there is none). A LAN is not one: a device there
// can take any number of IPv6 addresses.
func (p *Plan) vpn() netip.Prefix {
	if n, ok := p.Network.(vpnnet.Network); ok {
		return n.Prefix
	}
	return netip.Prefix{}
}

// PerSourceLimit reports whether login/enrollment failures are counted per source IP.
// When the gateway listens with TLS directly on a Tailscale address, the source Tailscale IP is visible, so counting
// is per IP. When listening on loopback (serve setup and local), every source appears as 127.0.0.1, so a single
// global counter is used.
func (p *Plan) PerSourceLimit() bool { return p.TLS && !p.Loopback }

// MakePlan validates the configuration (without touching files or sockets).
// Startup rules (docs/ARCHITECTURE.md):
//   - -listen only on loopback, the Tailscale address range, or the VPN network given by -allow-network (network:<port>)
//   - -tls-cert / -tls-key are required when listening anywhere other than loopback
//   - ICE uses only the host candidate of -ice-ip (or the -listen IP if not given)
//   - the RP ID equals the host of an allowed Origin or is its parent domain
func MakePlan(cfg Config) (*Plan, error) {
	nw, err := ParseAllowNetwork(cfg.AllowNetwork)
	if err != nil {
		return nil, err
	}
	var ip net.IP
	port, onNetwork, err := NetworkListenPort(cfg.Listen)
	if p, ok := splitPort(cfg.Listen); ok && cfg.AlsoListen != "" {
		port = p // the address is looked up while running
	} else if !onNetwork {
		ip, port, err = ValidateListen(cfg.Listen)
	}
	if err != nil {
		return nil, err
	}
	p := &Plan{ListenIP: ip, ListenPort: port, Loopback: ip.IsLoopback()}
	switch {
	case cfg.AlsoListen != "":
		if err := p.planBoth(cfg, nw); err != nil {
			return nil, err
		}
	case onNetwork && nw == nil:
		return nil, errors.New("listen = network:<port> requires allow-network (for example: allow-network = 10.8.0.0/24 if:wg0)")
	case onNetwork && cfg.ICEIP != "" && cfg.ICEIP != NetworkHost:
		return nil, errors.New("with listen = network:<port>, ice-ip must be network too (or left out)")
	case !onNetwork && cfg.ICEIP == NetworkHost:
		return nil, errors.New("ice-ip = network requires listen = network:<port>")
	case onNetwork:
		p.Network = nw
	}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return nil, errors.New("specify both -tls-cert and -tls-key")
	}
	p.TLS = cfg.TLSCert != ""
	if !p.Loopback && !p.TLS {
		return nil, fmt.Errorf("listening on a non-loopback address (%s) requires -tls-cert and -tls-key", cfg.Listen)
	}
	if cfg.ICEPort < 1 || cfg.ICEPort > 65535 {
		return nil, fmt.Errorf("invalid ICE port number (%d)", cfg.ICEPort)
	}
	if cfg.ICEPort == port {
		return nil, errors.New("ICE port must differ from the listen port")
	}
	p.ICEIP = ip
	if cfg.ICEIP != "" && p.Network == nil {
		if p.ICEIP, err = ValidateICEIP(cfg.ICEIP); err != nil {
			return nil, err
		}
	}
	for _, h := range cfg.AllowHosts {
		if err := ValidateAllowHost(h); err != nil {
			return nil, err
		}
	}
	rpID := cfg.RPID
	if rpID == "" {
		rpID = "localhost"
	}
	p.Origins, err = auth.AllowedOrigins(auth.OriginParams{
		RPID: rpID, ListenPort: port, Loopback: p.Loopback, TLS: p.TLS, AllowHosts: cfg.AllowHosts,
	})
	if err != nil {
		return nil, err
	}

	ps := strconv.Itoa(port)
	p.Hosts = map[string]bool{}
	if ip != nil {
		p.Hosts[net.JoinHostPort(ip.String(), ps)] = true
	}
	if p.Loopback {
		p.Hosts["localhost:"+ps] = true
	}
	for _, h := range cfg.AllowHosts {
		// Also accept the :443 form in case tailscale serve etc. passes the port. With TLS listening, also that port
		p.Hosts[h] = true
		p.Hosts[h+":443"] = true
		if p.TLS {
			p.Hosts[h+":"+ps] = true
		}
	}
	return p, nil
}

type enginePointer = atomic.Pointer[rtc.Engine]

// Server is the gateway itself.
type Server struct {
	webVer webVersionCache // the fingerprint of the served web files (webversion.go)
	dicts  dictCache       // dictionaries checked against their names (dict.go)
	conv   convState       // Japanese conversion (convapi.go)
	diag   *diag.Store     // input diagnostics (POST /api/diag; nil: not kept)
	prefs  *prefs.Store    // gesture settings (prefsapi.go; nil: not kept)
	cfg    Config
	plan   *Plan
	log    *slog.Logger
	certs  *tlscert.Reloader // only when listening with TLS
	auth   *auth.Service
	audit  *audit.Log
	admin  *admin.Server

	engine    enginePointer // nil while the allowed network is closed (network.go)
	lanEngine enginePointer // that of the allowed network when listening on Tailscale too (engine is Tailscale's then)
	gate      *networkGate  // nil unless listening on an allowed network
	tail      *tailPort     // nil unless listening on Tailscale and on an allowed network (tailport.go)
	link      helperLink
	cursor    *cursorRelay // relay of the host cursor (cursor.go)

	mu         sync.Mutex
	cur        *session
	closing    bool           // while shutting down, new screen-sharing connections are refused
	sessions   sync.WaitGroup // running handleWS calls (on shutdown, wait until their peers are closed)
	videoInfo  *ipc.Control
	textMethod *ipc.Control // committed-text input method last reported by the helper (text_method)
	// textMethodNow is a copy of textMethod's Method (the peer that counts inputs reads it without taking mu; it is
	// read while holding the peer's mu, so this avoids creating a lock ordering)
	textMethodNow atomic.Value
	textMethodLog *ratelimit.Bucket // switches written to the logs, so that a faulty helper cannot fill the audit log
	// helperLevel is the log level of what a helper reports whenever sharing starts on it. It is Debug on Windows:
	// there the reports come at every switch to the lock screen or a UAC prompt and back, and the other users of the
	// machine can read the event log
	helperLevel slog.Level
	scrollPref  *ipc.Control // scroll direction last reported by the helper (scroll_pref)
	clients     int          // number of authenticated screen-sharing connections (handleWS); at 0 the helper is asked to stop capturing
	// inputScene is the secure input scene the helper reported last (input_scene; "" if none). Replayed when the
	// control channel opens; never logged
	inputScene string
	// inputBlocked is the helper's last input_blocked (the host drops injected input, e.g. an elevated window is in
	// the foreground on Windows). Reset with inputScene; replayed when the control channel opens
	inputBlocked bool
	// noLock is why the desktop will not be locked after use (reason of no_lock; "": not told). The helper says it once
	// each time that capturing starts; replayed when the control channel opens
	noLock string
	// noPicture is why the helper has no picture (reason of no_picture; nil: not told). Until a video frame arrives or
	// capturing is not wanted any more; also while the helper connects again, as it does after a failure. Atomic: read
	// for every frame
	noPicture atomic.Pointer[string]
	// soundOn is the helper's last sound_state (sound.go)
	soundOn bool
	// fieldAsked is the last watch_field sent to the helper (textfield.go). fieldMu is taken before mu
	fieldMu    sync.Mutex
	fieldAsked bool

	// soundAsked is the last set_sound sent to the helper. soundMu is taken before mu
	soundMu      sync.Mutex
	soundAsked   bool
	soundStopped time.Time // when a helper that sent unwanted sound was last told to stop
	// stopped is why screen sharing was stopped on the host (reason of capture_closed; "" while it was not). Kept until
	// a client asks for sharing again (stopped.go); stoppedMu keeps the file in step with it (taken before mu)
	stopped      string
	stoppedTold  map[string]bool // login sessions that were told about it (guarded by mu)
	stoppedMu    sync.Mutex
	stoppedTimer *time.Timer // next try to write the file (guarded by stoppedMu)
	stops        []time.Time // recent stops on the host (guarded by mu; countStop)
	resumeAfter  time.Time   // "Reconnect" does not start sharing before this (guarded by mu)
	// lastActive is when each login session last had input, so that connecting again does not restart the idle
	// disconnect (guarded by mu)
	lastActive map[string]time.Time

	terms       map[*terminal]struct{} // the open channels for terminals (terminal.go; guarded by mu)
	termRefused refusals
	// counts matches the helper's input_counts replies to requests (input_counts capability)
	counts countsQueue
	// testToClient replaces the control channel of the current client (tests only)
	testToClient func(v any)

	// H.264 profile-level-id derived from the SPS of the actual stream. Reset to empty each time capturing starts
	// and when the helper disconnects. plidCh is closed once the profile-level-id is known (startPeer waits on it)
	plid   string
	plidCh chan struct{}
	// captureMu serializes calls to link.SetCapture (to deliver the latest clients value in order)
	captureMu sync.Mutex
	// screenMu does the same for link.SetScreen (screen.go). Taken before mu
	screenMu sync.Mutex
	// profileWait is the upper limit for waiting for the SPS while handling an offer
	profileWait time.Duration
	// live holds the settings applied immediately (ApplyLive)
	live atomic.Pointer[Live]
	// layoutLogged is the last host keyboard layout state that was logged (logHostLayout)
	layoutLogged atomic.Value
	// ownAudit reports whether the audit log was opened (and is to be closed) by the server itself
	ownAudit bool

	// Limits on what the helper causes (helpertrust.go)
	helperLog        *ratelimit.Bucket
	helperLogMissing atomic.Uint64
	clipAnnounce     clipAnnouncer
}

// New validates the configuration and creates a Server. It opens the credential store, the audit log, the admin
// socket and the ICE socket.
func New(cfg Config, log *slog.Logger) (_ *Server, err error) {
	if cfg.RPID == "" {
		cfg.RPID = "localhost"
	}
	if cfg.RPName == "" {
		cfg.RPName = "y2-remote"
	}
	plan, err := MakePlan(cfg)
	if err != nil {
		return nil, err
	}
	if err := plan.CheckOS(runtime.GOOS); err != nil {
		return nil, err
	}
	if cfg.HostLayout == "" {
		cfg.HostLayout = DefaultHostLayout
	}
	if !validHostLayouts[cfg.HostLayout] {
		return nil, fmt.Errorf("host keyboard layout must be us or jp (given: %q)", cfg.HostLayout)
	}
	if err := ValidateIdle(cfg.IdleTimeout, cfg.IdleWarn); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, plan: plan, log: log, textMethodLog: newTextMethodLog(), helperLog: ratelimit.New(helperLogRate, helperLogBurst)}
	if s.lowTrust() {
		log.Info("the helper is trusted less: no automatic copies to devices, and its text and keyboard layout are not used", "helper_trust", cfg.HelperTrust)
	}
	if runtime.GOOS == "windows" {
		s.helperLevel = slog.LevelDebug
	}
	var closers []func()
	defer func() {
		if err != nil {
			for i := len(closers) - 1; i >= 0; i-- {
				closers[i]()
			}
		}
	}()

	if plan.TLS {
		// If it cannot be read, refuse to start with an error that shows the cause (group, missing file, mismatched
		// pair, expired)
		if s.certs, err = tlscert.New(cfg.TLSCert, cfg.TLSKey, log.With("component", "tls")); err != nil {
			return nil, err
		}
		cur := s.certs.Current()
		log.Info("TLS certificate loaded", append([]any{"cert", cfg.TLSCert}, tlscert.Describe(cur)...)...)
		if bad := tlscert.Uncovered(cur, cfg.AllowHosts); len(bad) > 0 {
			log.Warn("some allowed Hosts are not covered by the certificate (the browser will show a certificate error)", "hosts", bad)
		}
	}

	s.storeLive(Live{IdleTimeout: cfg.IdleTimeout, IdleWarn: cfg.IdleWarn, HostLayout: cfg.HostLayout, Client: DefaultClientDefaults})
	if cfg.Audit != nil {
		s.audit = cfg.Audit
	} else {
		if cfg.AuditPath == "" {
			if cfg.AuditPath, err = audit.DefaultPath(); err != nil {
				return nil, err
			}
		}
		if s.audit, err = audit.Open(cfg.AuditPath); err != nil {
			return nil, err
		}
		s.ownAudit = true
		closers = append(closers, func() { s.audit.Close() })
	}
	s.loadStopped()
	// Input diagnostics ("Save diagnostics" in the HUD) are kept next to the audit log (internal/diag)
	if p := s.audit.Path(); p != "" {
		s.diag = diag.NewStore(filepath.Dir(p))
	}

	if cfg.CredDir == "" {
		if cfg.CredDir, err = auth.DefaultCredentialDir(); err != nil {
			return nil, err
		}
	}
	store, err := auth.OpenStore(cfg.CredDir, cfg.RPID)
	if err != nil {
		return nil, err
	}
	if s.auth, err = auth.NewService(auth.Config{RPID: cfg.RPID, RPName: cfg.RPName, Origins: plan.Origins, PerSourceLimit: plan.PerSourceLimit(), VPN: plan.vpn(), SessionExtra: s.sessionExtra, Selftest: cfg.DevSelftest},
		store, s.audit, log.With("component", "auth")); err != nil {
		return nil, err
	}
	s.auth.Sessions.OnRevoke = s.onSessionRevoked
	// The gesture settings are kept in the state directory too, by RP ID like the passkeys (internal/prefs). Nothing
	// else depends on them, so a problem with their file does not keep the gateway from starting
	if p := s.audit.Path(); p != "" {
		if s.prefs, err = prefs.Open(filepath.Join(filepath.Dir(p), "prefs"), cfg.RPID, credentialIDs(store), log); err != nil {
			log.Warn("the gesture settings cannot be used", "err", err)
			s.prefs, err = nil, nil
		}
	}
	s.auth.OnDelete = s.forgetPrefs

	if plan.Network == nil {
		e, err := rtc.NewEngine(plan.ICEIP, cfg.ICEPort)
		if err != nil {
			return nil, err
		}
		s.engine.Store(e)
		closers = append(closers, e.Close)
	}

	if s.admin, err = admin.Listen(cfg.AdminSocket, s.enroll, log.With("component", "admin")); err != nil {
		return nil, err
	}
	s.admin.SetHandler(cfg.AdminHandler)

	if plan.Network != nil {
		s.gate = s.newNetworkGate()
	}
	if plan.Tailnet {
		s.tail = s.newTailPort()
	}
	s.plidCh = make(chan struct{})
	s.profileWait = 3 * time.Second
	s.cursor = newCursorRelay(s.cursorTarget)
	h := gwipc.Handlers{
		OnVideo:        s.onHelperVideo,
		OnSound:        s.onHelperSound,
		OnControl:      s.onHelperControl,
		OnCursorShape:  s.cursor.onShape,
		OnCursorState:  s.cursor.onState,
		OnStatus:       func(gwipc.Status) { s.pushHelperStatus() },
		OnClipControl:  func(c *ipc.ClipControl) { s.onHelperClip(c) },
		OnClipData:     func(d *ipc.ClipData) { s.onHelperClip(d) },
		OnCaptureStart: s.pushHelperState,
	}
	if cfg.Socket == ipc.HelperAuto {
		// Windows: the user helper and the secure desktop helper of the console session (decisions D22 and D23)
		s.link = gwipc.NewPair(ipc.HelperAuto, ipc.HelperAutoSecure, h, log.With("component", "ipc"))
	} else {
		s.link = gwipc.NewLink(cfg.Socket, h, log.With("component", "ipc"))
	}
	return s, nil
}

// helperLink is the helper connection: a gwipc.Link, or a gwipc.Pair on Windows (HelperAuto).
type helperLink interface {
	Run(ctx context.Context)
	Status() gwipc.Status
	Send(m ipc.Message) error
	SendKey(k *ipc.Key, source string) error
	RequestKeyframe()
	SetCapture(want bool)
	AskAgain()
	SetScreen(w, h int)
	BeginShutdown()
}

// onHelperVideo derives the profile-level-id from the SPS of a keyframe, then passes the video to each peer.
func (s *Server) onHelperVideo(f *ipc.VideoFrame) {
	if s.stoppedReason() != "" {
		return // stopped on the host: nothing is shown, whatever the helper sends
	}
	if s.noPicture.Load() != nil && s.noPicture.Swap(nil) != nil {
		s.sendToClient(noPictureMsg(""))
	}
	if f.Keyframe {
		if plid, ok := rtc.ProfileLevelID(f.Data); ok {
			s.mu.Lock()
			prev := s.plid
			if prev != plid {
				s.plid = plid
				if prev == "" {
					close(s.plidCh)
				}
			}
			s.mu.Unlock()
			if prev != plid {
				s.logHelper(s.helperLevel, "video H.264 profile-level-id (from SPS)", "profile_level_id", plid, "level", rtc.LevelName(plid), "previous", prev)
			}
		}
	}
	for _, e := range s.engines() {
		e.WriteFrame(f)
	}
}

// resetProfileLocked resets the profile-level-id and the video parameters to unknown (call with s.mu held).
func (s *Server) resetProfileLocked() {
	if s.plid != "" {
		s.plid = ""
		s.plidCh = make(chan struct{})
	}
	s.videoInfo = nil
}

// profileLevelID returns the profile-level-id derived from the SPS. If it is not known yet, it waits up to
// profileWait, and if it is still unknown, returns the default (level 3.1).
func (s *Server) profileLevelID(ss *session) string {
	s.mu.Lock()
	plid, ch, stopped := s.plid, s.plidCh, s.stopped != ""
	s.mu.Unlock()
	if stopped {
		return rtc.DefaultProfileLevelID // no video comes; the client connects again to resume
	}
	if plid == "" {
		t := time.NewTimer(s.profileWait)
		defer t.Stop()
		select {
		case <-ch:
		case <-t.C:
		case <-ss.ctx.Done():
		}
		s.mu.Lock()
		plid = s.plid
		s.mu.Unlock()
	}
	if plid == "" {
		ss.log.Warn("no video SPS received; negotiating with the default profile-level-id", "profile_level_id", rtc.DefaultProfileLevelID)
		return rtc.DefaultProfileLevelID
	}
	return plid
}

// updateCapture asks the helper to start or stop capturing the screen according to the number of connected clients
// (never while sharing is stopped on the host).
func (s *Server) updateCapture() {
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	s.mu.Lock()
	want := s.clients > 0 && s.stopped == ""
	if !want {
		s.inputScene = "" // the helper reports the scene again when capturing starts
		s.inputBlocked = false
		s.noLock = ""
		s.soundOn = false
		s.noPicture.Store(nil)
	}
	s.mu.Unlock()
	if s.link != nil { // test servers without a helper connection
		s.link.SetCapture(want)
	}
}

func (s *Server) enroll(isAdmin, first bool, label string) (admin.Response, error) {
	tok, e, err := s.auth.IssueEnroll(isAdmin, first, label)
	if err != nil {
		return admin.Response{}, err
	}
	return admin.Response{Token: tok, Expires: e.Expires, URLs: s.auth.EnrollURLs(tok), RPID: s.cfg.RPID, Admin: e.Admin, Label: label}, nil
}

// Run runs the HTTP server, the helper connection and the admin socket until ctx is done.
func (s *Server) Run(ctx context.Context) error {
	defer func() {
		for _, e := range s.engines() {
			e.Close()
		}
	}()
	if s.ownAudit {
		defer s.audit.Close()
	}
	defer s.auth.FlushFailures()
	var lns []net.Listener // none yet when listening on an allowed network
	if s.plan.Network == nil {
		var err error
		if lns, err = s.listen(); err != nil {
			s.admin.Close()
			return err
		}
	}
	limit := newConnLimit(maxConns, maxConnsPerSource, s.log)
	limit.vpn = s.plan.vpn()
	srv := newHTTPServer(s.Handler())
	srv.ConnState = limit.connState
	scheme := "http"
	if s.certs != nil {
		scheme = "https"
		// On every handshake (at most once per second) check the files for updates and reload them if updated
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: s.certs.GetCertificate}
	}
	// The helper connection and the admin socket are stopped only after the screen-sharing session is closed
	// (to deliver release_all on disconnect to the helper, and to write the statistics and the audit log)
	backCtx, stopBack := context.WithCancel(context.Background())
	defer stopBack()
	linkDone := make(chan struct{})
	go func() {
		defer close(linkDone)
		s.link.Run(backCtx)
	}()
	go s.admin.Serve(backCtx)
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		if s.gate != nil {
			s.gate.stop()
		}
		s.shutdown(srv)
		stopBack()
		select {
		case <-linkDone:
		case <-time.After(2 * time.Second):
		}
	}()
	recs := s.auth.Store.Records()
	admins := s.auth.Store.AdminCount()
	msg, listen, ice, also := "listening", "", "", []string(nil)
	if s.plan.Network != nil {
		msg, listen, ice = "starting; listening only while the allowed network is present", s.plan.Network.String(), "same"
		if s.plan.Tailnet {
			also = append(also, s.cfg.Listen)
		}
	} else {
		listen, ice = scheme+"://"+lns[0].Addr().String()+"/", s.engine.Load().Addr()
		for _, l := range lns[1:] {
			also = append(also, l.Addr().String())
		}
	}
	s.logWebVersion()
	s.log.Info(msg,
		"listen", listen,
		"also_listening", also,
		"origins", s.plan.Origins,
		"ice", ice,
		"rp_id", s.cfg.RPID,
		"credentials", fmt.Sprintf("%s (%d, of which %d admin)", s.auth.Store.Path(), len(recs), admins),
		"audit_log", s.audit.Path(),
		"admin_socket", s.cfg.AdminSocket,
		"allow_hosts", s.cfg.AllowHosts,
		"socket", s.cfg.Socket)
	if admins == 0 {
		s.log.Warn("no admin passkey is registered; issue an enrollment URL with `y2-remote-gateway enroll --admin`")
	}
	if s.cfg.OnListening != nil {
		s.cfg.OnListening()
	}
	serveWith := func(limit *connLimit) func(net.Listener) error {
		return func(l net.Listener) error {
			l = limit.wrap(l)
			if s.certs != nil {
				return srv.ServeTLS(l, "", "")
			}
			return srv.Serve(l)
		}
	}
	serve := serveWith(limit)
	if s.gate != nil {
		go s.serveNetworks(ctx, serveWith, limit)
		<-shutdownDone // a network that goes away is not an error
		return nil
	}
	errc := make(chan error, len(lns))
	for _, l := range lns {
		go func(l net.Listener) { errc <- serve(l) }(l)
	}
	err := <-errc
	if !errors.Is(err, http.ErrServerClosed) {
		_ = srv.Close()
		return err
	}
	<-shutdownDone // Serve returns as soon as Shutdown starts, so wait for the shutdown to finish
	return nil
}

// newHTTPServer returns the HTTP server with limits on slow or idle connections and on the header size.
func newHTTPServer(h http.Handler) *http.Server {
	// HTTP/1.1 only, also with TLS: HTTP/2 would allow hundreds of requests at once over each connection, and maxConns
	// would not bound them
	var proto http.Protocols
	proto.SetHTTP1(true)
	return &http.Server{
		Protocols:         &proto,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second, // the WebSocket clears it after the upgrade (handleWS)
		WriteTimeout:      60 * time.Second, // likewise
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// listen opens the HTTP listeners. The first one is -listen. When listening on loopback, the gateway also holds
// the same port on 127.0.0.1 and ::1: browsers resolve localhost to both and may try ::1 first, so a port left free
// on the other address could be taken by another user of the machine, who would then receive the browser's
// requests (and the session cookie). If one of them is in use, the gateway refuses to start. If the machine has no
// IPv6 loopback, ::1 is skipped (browsers cannot connect to it either).
func (s *Server) listen() ([]net.Listener, error) {
	addrs := []string{s.cfg.Listen}
	if s.plan.Loopback {
		ps := strconv.Itoa(s.plan.ListenPort)
		for _, a := range []string{net.JoinHostPort("127.0.0.1", ps), net.JoinHostPort("::1", ps)} {
			if !sameAddr(a, s.cfg.Listen) {
				addrs = append(addrs, a)
			}
		}
	}
	var lns []net.Listener
	closeAll := func() {
		for _, l := range lns {
			_ = l.Close()
		}
	}
	for i, a := range addrs {
		host, _, _ := net.SplitHostPort(a)
		network := "tcp4"
		if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
			network = "tcp6"
		}
		l, err := netutil.Listen(network, a) // exclusive on Windows (SO_EXCLUSIVEADDRUSE)
		if err != nil {
			if i > 0 && network == "tcp6" && netutil.IsAddrUnavailable(err) {
				s.log.Info("IPv6 loopback is not available; not listening on it", "addr", a, "err", err)
				continue
			}
			closeAll()
			if netutil.IsAddrInUse(err) {
				s.audit.Write("listen_conflict", map[string]any{"addr": a})
				s.log.Error("the listen port is in use by another program; refusing to start (another user may be holding it)",
					"addr", a, "listen", s.cfg.Listen)
				return nil, fmt.Errorf("listen address %s is in use by another program: %w", a, err)
			}
			return nil, err
		}
		lns = append(lns, l)
	}
	return lns, nil
}

// sameAddr reports whether two host:port values name the same address.
func sameAddr(a, b string) bool {
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil || ap != bp {
		return false
	}
	ai, bi := net.ParseIP(ah), net.ParseIP(bh)
	return ai != nil && bi != nil && ai.Equal(bi)
}

// shutdownWait is the upper limit for waiting for the screen-sharing session to close on shutdown.
const shutdownWait = 3 * time.Second

// shutdown stops accepting new connections, closes the connected screen sharing (statistics, peer shutdown,
// release_all on disconnect) and waits until that is done. WebSockets are hijacked, so http.Server.Shutdown does not
// close them.
func (s *Server) shutdown(srv *http.Server) {
	s.log.Info("shutting down; closing connected sessions")
	if s.link != nil {
		s.link.BeginShutdown()
	}
	s.mu.Lock()
	s.closing = true
	cur := s.cur
	s.mu.Unlock()
	if cur != nil {
		cur.end("gateway_shutdown")
		cur.send(signalMsg{Type: "error", Message: "the gateway is shutting down", Code: "shutdown"})
	}
	s.closeSession(nil)
	shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv.Shutdown(shCtx)
	cancel()
	done := make(chan struct{})
	go func() {
		s.sessions.Wait()
		close(done)
	}()
	select {
	case <-done:
		s.log.Info("sessions closed")
	case <-time.After(shutdownWait):
		s.log.Warn("timed out waiting for sessions to close")
	}
}

// Static files. public ones are served even without authentication (only what the login page needs)
var (
	publicFiles  = map[string]string{"/login.js": "login.js", "/webauthn.js": "webauthn.js", "/style.css": "style.css", "/i18n.js": "i18n.js", "/i18n/ja.js": "i18n/ja.js", "/session.js": "session.js"}
	privateFiles = map[string]string{"/app.js": "app.js", "/admin.js": "admin.js", "/keyinput.js": "keyinput.js", "/touch.js": "touch.js", "/cursor.js": "cursor.js", "/sdp.js": "sdp.js",
		"/keychars.js": "keychars.js", "/clipboard.js": "clipboard.js", "/layout.js": "layout.js", "/softkeys.js": "softkeys.js",
		"/suggest.js": "suggest.js", "/romaji.js": "romaji.js", "/flick.js": "flick.js", "/swipe.js": "swipe.js", "/sound.js": "sound.js",
		"/fit.js": "fit.js", "/shortcuts.js": "shortcuts.js", "/autokbd.js": "autokbd.js", "/touchbar.js": "touchbar.js", "/practice.js": "practice.js"}
	// terminalFiles are private too, and only there when terminals are switched on (docs/TERMINAL.md)
	terminalFiles = map[string]string{"/terminal.js": "terminal.js", "/termkeys.js": "termkeys.js", "/terminal.css": "terminal.css",
		"/vendor/xterm/xterm.js": "vendor/xterm/xterm.js", "/vendor/xterm/xterm.css": "vendor/xterm/xterm.css",
		"/vendor/xterm/addon-unicode11.js": "vendor/xterm/addon-unicode11.js"}
)

// The practice page is index.html with practice.js before app.js: the same page, with a computer that exists only in the
// browser. It does not use the host (no /ws): app.js sees the script tag and does not connect if practice.js did not run
const (
	appScript      = `<script src="/app.js"></script>`
	practiceScript = `<script src="/practice.js"></script>`
)

// Handler returns the HTTP handler (also used by tests).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.Register(mux)
	mux.HandleFunc("POST /api/settings/confirm", s.auth.Post(s.handleSettings(false)))
	mux.HandleFunc("POST /api/settings/revert", s.auth.Post(s.handleSettings(true)))
	mux.HandleFunc("POST /api/diag", s.auth.Post(s.handleDiag))
	mux.HandleFunc("GET /api/prefs", s.handlePrefsGet)
	mux.HandleFunc("POST /api/prefs", s.auth.Post(s.handlePrefsSave))
	mux.HandleFunc("POST /api/conv", s.auth.Post(s.handleConv))
	mux.HandleFunc("GET /dict/{name}", s.handleDict)
	mux.HandleFunc("GET /ws", s.handleWS)
	// Navigations cannot carry the session binding, so pages are chosen by the cookie alone. They contain no data;
	// the app page asks /api/session (which needs the binding) and goes back to the login page if that fails
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.SessionFromCookie(r); ok {
			s.serveFile(w, r, "index.html")
			return
		}
		s.serveFile(w, r, "login.html") // only the login page when not authenticated
	})
	mux.HandleFunc("GET /practice", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.SessionFromCookie(r); !ok {
			s.serveFile(w, r, "login.html") // login.js comes back here
			return
		}
		b, err := os.ReadFile(filepath.Join(s.cfg.WebDir, "index.html"))
		_, serr := os.Stat(filepath.Join(s.cfg.WebDir, "practice.js"))
		if err != nil || serr != nil || bytes.Count(b, []byte(appScript)) != 1 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Clear-Site-Data", clearCache)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(bytes.Replace(b, []byte(appScript), []byte(practiceScript+"\n"+appScript), 1))
	})
	mux.HandleFunc("GET /enroll", func(w http.ResponseWriter, r *http.Request) { s.serveFile(w, r, "login.html") })
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.SessionFromCookie(r); !ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.serveFile(w, r, "admin.html")
	})
	for p, f := range publicFiles {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) { s.serveFile(w, r, f) })
	}
	private := func(files map[string]string) {
		for p, f := range files {
			mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
				if _, ok := s.auth.SessionFromCookie(r); !ok {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				s.serveFile(w, r, f)
			})
		}
	}
	private(privateFiles)
	if s.cfg.ShellSocket != "" {
		private(terminalFiles)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// DNS rebinding protection: reject unless Host is the listen address, localhost or an explicitly allowed name
		if !s.plan.Hosts[r.Host] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.Header.Get("Service-Worker") == "script" { // browsers send it with every check for a new version
			h.Set("Content-Type", "text/javascript; charset=utf-8")
			h.Set("Service-Worker-Allowed", "/") // else the browser refuses it for one whose scope was widened
			h.Set("Clear-Site-Data", clearCache)
			_, _ = io.WriteString(w, removeServiceWorker)
			return
		}
		// Always the whole file: "not modified" would confirm what another program left in the browser's cache
		for _, k := range conditionalHeaders {
			r.Header.Del(k)
		}
		mux.ServeHTTP(w, r)
	})
}

var conditionalHeaders = []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range", "Range"}

// removeServiceWorker is served in place of every service worker. y2-remote has none: one that a browser has for this
// address was left by something else that was reached here (another program on the port behind `tailscale serve`, for
// example), and would go on changing the pages. This one takes its place, removes itself and loads the pages again.
const removeServiceWorker = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil((async () => {
  for (const k of await caches.keys()) await caches.delete(k);
  await self.registration.unregister();
  for (const c of await self.clients.matchAll({ type: 'window' })) await c.navigate(c.url);
})()));
`

// clearCache is the Clear-Site-Data of the pages: nothing of y2-remote but the dictionaries (dict.go) is ever cached
// (Cache-Control: no-store), so what a browser has cached for this address can be something else's, and must not be used
// for the scripts of a page. The price is that opening a page loads the dictionary again.
const clearCache = `"cache"`

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	if strings.HasSuffix(name, ".html") {
		w.Header().Set("Clear-Site-Data", clearCache)
	}
	f, err := os.Open(filepath.Join(s.cfg.WebDir, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// ---- helper -> client ----

// newTextMethodLog allows 30 records at once and one more each minute.
func newTextMethodLog() *ratelimit.Bucket { return ratelimit.New(1.0/60, 30) }

func (s *Server) onHelperControl(c *ipc.Control) {
	switch c.Kind {
	case ipc.CtrlVideoInfo:
		s.mu.Lock()
		cp := *c
		prev := s.videoInfo
		s.videoInfo = &cp
		s.mu.Unlock()
		if prev == nil || prev.Width != cp.Width || prev.Height != cp.Height || prev.FPS != cp.FPS || prev.Encoder != cp.Encoder {
			s.logHelper(s.helperLevel, "helper video parameters", "size", fmt.Sprintf("%dx%d", c.Width, c.Height), "fps", c.FPS, "encoder", c.Encoder)
		}
		s.sendToClient(videoInfoMsg(c))
	case ipc.CtrlInputEcho:
		if s.lowTrust() { // it could pose as a message of y2-remote
			return
		}
		s.sendToClient(map[string]any{"type": "input_echo", "text": c.Text})
	case ipc.CtrlTextMethod:
		s.mu.Lock()
		cp := *c
		prev := s.textMethod
		s.textMethod = &cp
		s.textMethodNow.Store(cp.Method)
		cur := s.cur
		s.mu.Unlock()
		if (prev == nil || prev.Method != c.Method) && s.textMethodLog.Allow() {
			s.logHelper(s.helperLevel, "committed-text input method", "method", c.Method, "methods", c.Methods)
			// Record a switch (IBus <-> clipboard) with a timestamp. previous is empty for the first notice of a session
			rec := map[string]any{"method": c.Method, "previous": ""}
			if prev != nil {
				rec["previous"] = prev.Method
			}
			if cur != nil {
				rec["session"], rec["conn"] = audit.Ref(cur.sid), cur.conn
			}
			s.audit.Write("text_method", rec)
		}
		s.sendToClient(textMethodMsg(c))
	case ipc.CtrlScrollPref:
		s.mu.Lock()
		cp := *c
		s.scrollPref = &cp
		s.mu.Unlock()
		s.logHelper(slog.LevelInfo, "host scroll direction", "natural", *c.Natural)
		s.sendToClient(scrollPrefMsg(c))
	case ipc.CtrlCursorMode:
		s.logHelper(s.helperLevel, "cursor drawing mode", "mode", c.Mode, "modes", c.Modes)
		s.cursor.onMode(c)
	case ipc.CtrlIMEReverted:
		// The host input source (the IBus global engine) was changed from outside and the helper switched it back to
		// y2-remote-commit. The client tells the user, once per connection, to use the local IME
		s.logHelper(slog.LevelInfo, "notifying the client that the helper restored the host input source")
		s.sendToClient(map[string]any{"type": "ime_reverted"})
	case ipc.CtrlInputScene:
		// Secure input scenes and refusals are passed on without any log line (docs/SECURE-INPUT.md)
		s.mu.Lock()
		s.inputScene = c.Scene
		s.mu.Unlock()
		s.sendToClient(inputSceneMsg(c.Scene))
	case ipc.CtrlSecureInputRefused:
		s.sendToClient(map[string]any{"type": "secure_input_refused"})
	case ipc.CtrlTextUndelivered:
		// Committed text was dropped on the host because no text input has the focus there. The helper logs it; the
		// client shows a notice (nothing about the text)
		s.sendToClient(map[string]any{"type": "text_undelivered"})
	case ipc.CtrlInputBlocked:
		// The host drops the helper's injected input (Windows: an elevated window is in the foreground; UIPI). The
		// helper sends only changes; the client shows a notice while it lasts
		s.mu.Lock()
		changed := s.inputBlocked != *c.Active
		s.inputBlocked = *c.Active
		s.mu.Unlock()
		if changed {
			s.logHelper(s.helperLevel, "helper reports injected input blocked by the host", "blocked", *c.Active)
		}
		s.sendToClient(inputBlockedMsg(*c.Active))
	case ipc.CtrlNoPicture:
		// Kept for a client whose control channel opens later (the helper tells it once)
		if prev := s.noPicture.Swap(&c.Reason); prev == nil || *prev != c.Reason {
			s.logHelper(s.helperLevel, "the helper has no picture", "reason", c.Reason)
		}
		s.sendToClient(noPictureMsg(c.Reason))
	case ipc.CtrlNoLock:
		s.logHelper(slog.LevelWarn, "the helper cannot lock the desktop after use", "reason", c.Reason)
		s.mu.Lock()
		s.noLock = c.Reason
		s.mu.Unlock()
		s.sendToClient(noLockMsg(c.Reason))
	case ipc.CtrlSoundState:
		s.setSoundState(*c.Active)
	case ipc.CtrlTextField:
		s.onTextField(*c.Active)
	case ipc.CtrlInputCounts:
		s.counts.deliver(*c.Counts)
	case ipc.CtrlCaptureClosed:
		// The screen sharing session was closed on the host (e.g. GNOME's stop button); the helper keeps running.
		// Sharing stays stopped until a client asks for it again ("Reconnect"; stopped.go)
		s.logHelper(slog.LevelInfo, "the host closed screen sharing", "reason", c.Reason)
		reason := c.Reason
		if s.setStopped(reason) == "" {
			if s.countStop(time.Now(), reason) && reason != ipc.CaptureClosedRepeated {
				reason = ipc.CaptureClosedRepeated // the helper did not count them all, for example after a restart
				s.setStopped(reason)
			}
			s.audit.Write("sharing_stopped", map[string]any{"reason": reason})
		}
		s.closeTerminals(termStopped)
		s.mu.Lock()
		s.resetProfileLocked() // the next capture is a new stream: wait for its SPS
		s.inputScene = ""
		s.inputBlocked = false
		s.mu.Unlock()
		s.updateCapture() // capture_stop, also if the helper started again on a capture_start that was on its way
		s.mu.Lock()
		cur := s.cur
		s.mu.Unlock()
		if cur != nil && (cur.peer() != nil || s.testToClient != nil) {
			s.tellStopped(cur.sid, reason, s.sendArrived(cur))
		} else {
			s.sendToClient(captureClosedMsg(reason))
		}
	}
}

// cursorTarget returns the current client's peer (nil if none).
func (s *Server) cursorTarget() cursorTarget {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil {
		return nil
	}
	if p := cur.peer(); p != nil {
		return p
	}
	return nil
}

func scrollPrefMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "scroll_pref", "natural": *c.Natural}
}

func textMethodMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "text_method", "method": c.Method, "methods": c.Methods}
}

func videoInfoMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "video_info", "width": c.Width, "height": c.Height, "fps": c.FPS, "encoder": c.Encoder}
}

func (s *Server) helperStatusMsg() map[string]any {
	st := s.link.Status()
	caps := st.Hello.Capabilities
	if caps == nil {
		caps = []string{}
	}
	return map[string]any{"type": "helper", "connected": st.Connected, "platform": st.Hello.Platform, "capabilities": caps,
		"host_layout_info": s.hostLayout(), "copy_by_tap": s.lowTrust(), "sound": s.soundAvailable(), "fit_screen": s.helperHas(ipc.CapFitScreen),
		"text_field": s.fieldAvailable()}
}

func (s *Server) pushHelperStatus() {
	s.logHostLayout()
	if !s.link.Status().Connected {
		s.mu.Lock()
		s.resetProfileLocked()
		s.textMethod = nil
		s.textMethodNow.Store("")
		s.scrollPref = nil
		s.inputScene = ""
		s.inputBlocked = false
		s.noLock = ""
		s.soundOn = false
		s.mu.Unlock()
		s.cursor.reset()
		s.counts.reset()
		s.clipAnnounce.drop()
	}
	s.sendToClient(s.helperStatusMsg())
	// The helper's capabilities may have changed: the client gets the server's clipboard policy again, and a newly
	// connected helper its per-capture settings
	if p := s.curPeer(); p != nil {
		p.SetClipPolicy(s.clipServerPolicy()) // also sends the effective policy to the helper
		s.sendHostLayout()
	} else {
		s.pushHelperState()
	}
}

func (s *Server) sendToClient(v any) {
	if s.testToClient != nil {
		s.testToClient(v)
		return
	}
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur != nil && cur.peer() != nil {
		cur.peer().SendControl(v)
	}
}

// sendArrived returns the function that sends to this connection's client and reports when the message arrived.
func (s *Server) sendArrived(ss *session) func(v any, arrived func()) {
	return func(v any, arrived func()) {
		if s.testToClient != nil {
			s.testToClient(v)
			arrived()
		} else if p := ss.peer(); p != nil {
			p.SendControlArrived(v, arrived)
		}
	}
}

// ---- sessions ----

// session is one client (WebSocket + PeerConnection). Only one is active at a time.
type session struct {
	sid    string // login session ID (written to the audit log via audit.Ref)
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	log    *slog.Logger
	local  netip.Addr // address of this machine that the WebSocket came in on

	mu sync.Mutex
	p  *rtc.Peer

	// Records of the disconnect reason (client_connected / client_disconnected in the audit log)
	conn        string    // connection identifier (to match the start and end records; distinct from the login session)
	remote      string    // client address
	started     time.Time // time the WebSocket was accepted
	idleFrom    time.Time // where the idle time counts from before any input (set before the session is shared)
	endReason   string    // reason detected by the gateway (the first one is kept)
	clientClose string    // reason reported by the client for disconnecting on its own (close_*)
	connectWhy  string    // reason reported by the client for starting the connection (connect_*)
	lastEvent   string    // the client's last event (page_hidden etc.)
	lastEventAt time.Time
	peerState   string // WebRTC connection state (the last one)
	iceState    string // ICE connection state (the last one)
	wsClose     int    // WebSocket close code (close from the client; -1 if none)
}

// end records the disconnect reason detected by the gateway (the first recorded reason is kept).
func (ss *session) end(reason string) {
	ss.mu.Lock()
	if ss.endReason == "" {
		ss.endReason = reason
	}
	ss.mu.Unlock()
}

// ended reports whether a reason for ending has been recorded.
func (ss *session) ended() bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.endReason != ""
}

// clientEvent records an event reported by the client.
func (ss *session) clientEvent(ev string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	switch {
	case rtc.IsCloseEvent(ev):
		if ss.clientClose == "" {
			ss.clientClose = ev
		}
	case strings.HasPrefix(ev, "connect_"):
		ss.connectWhy = ev
	}
	ss.lastEvent, ss.lastEventAt = ev, time.Now()
}

// disconnectRecord builds the disconnect record (client_disconnected in the audit log).
// reason is "client:" plus the reason if the client reported one, otherwise the reason detected by the gateway.
func (ss *session) disconnectRecord(now time.Time) map[string]any {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	reason := ss.endReason
	if ss.clientClose != "" {
		reason = "client:" + strings.TrimPrefix(ss.clientClose, "close_")
	}
	if reason == "" {
		reason = "unknown"
	}
	rec := map[string]any{
		"session": audit.Ref(ss.sid), "conn": ss.conn, "remote": ss.remote,
		"started":    ss.started.UTC().Format(time.RFC3339Nano),
		"ended":      now.UTC().Format(time.RFC3339Nano),
		"duration_s": math.Round(now.Sub(ss.started).Seconds()*10) / 10,
		"reason":     reason, "gateway_reason": ss.endReason,
		"peer_state": ss.peerState, "ice_state": ss.iceState,
	}
	if ss.wsClose >= 0 {
		rec["ws_close_code"] = ss.wsClose
	}
	if ss.connectWhy != "" {
		rec["connect_reason"] = ss.connectWhy
	}
	if ss.lastEvent != "" {
		rec["last_client_event"] = ss.lastEvent
		rec["last_client_event_ago_s"] = math.Round(now.Sub(ss.lastEventAt).Seconds()*10) / 10
	}
	return rec
}

// wsEndReason determines the disconnect reason from how reading the WebSocket ended.
// When the client closed it (close frame), the close code is recorded, and if the reason string is a close_* from
// ClientEvents, that is recorded too.
func (ss *session) wsEndReason(err error) {
	if ss.ctx.Err() != nil {
		ss.end("canceled") // a reason was recorded before stopping (replaced, revoked, shutdown, WebRTC ended, etc.)
		return
	}
	if code := websocket.CloseStatus(err); code != -1 {
		var ce websocket.CloseError
		ss.mu.Lock()
		ss.wsClose = int(code)
		ss.mu.Unlock()
		if errors.As(err, &ce) && rtc.IsCloseEvent(ce.Reason) {
			ss.clientEvent(ce.Reason)
		}
		ss.end("ws_closed")
		return
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		ss.end("ws_eof") // TCP dropped without a close frame
		return
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		ss.end("ws_timeout")
		return
	}
	ss.end("ws_error")
}

func (ss *session) peer() *rtc.Peer {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.p
}

// halt stops input, video and the clipboard at once. The client is told why after that, which can take a while when it
// does not read.
func (ss *session) halt() {
	if p := ss.peer(); p != nil {
		p.Halt()
	}
}

func (ss *session) send(v any) {
	ctx, cancel := context.WithTimeout(ss.ctx, 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, ss.ws, v); err != nil {
		ss.end("ws_write_failed")
		ss.cancel()
	}
}

// closeSession closes the current session. If only is non-nil, it closes only when that session is the current one.
func (s *Server) closeSession(only *session) {
	s.mu.Lock()
	cur := s.cur
	if cur == nil || (only != nil && cur != only) {
		s.mu.Unlock()
		return
	}
	s.cur = nil
	s.mu.Unlock()
	cur.cancel()
}

// onSessionRevoked closes the connected screen sharing when the login session is revoked (logout, credential
// removal, expiry).
func (s *Server) onSessionRevoked(id string) {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur != nil && cur.sid == id {
		if cur.ended() {
			return // already disconnecting for another reason (e.g. the idle disconnect, which ends the session itself)
		}
		cur.log.Info("disconnecting because the login session was revoked")
		cur.end("session_revoked")
		go func() {
			cur.halt()
			cur.send(signalMsg{Type: "error", Message: "the login session was revoked", Code: "unauthenticated"})
			cur.cancel()
		}()
	}
}

type signalMsg struct {
	Type      string                   `json:"type"`
	SDP       string                   `json:"sdp,omitempty"`
	Candidate *webrtc.ICECandidateInit `json:"candidate,omitempty"`
	Message   string                   `json:"message,omitempty"`
	Code      string                   `json:"code,omitempty"`
	InputHold bool                     `json:"input_hold,omitempty"` // offer: the page answers the control message input_hold
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// The Origin must exactly match an allowed Origin, and there must be a valid login session
	origin := r.Header.Get("Origin")
	if !s.auth.OriginAllowed(origin) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	sess, ok := s.auth.SessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	u, err := url.Parse(origin)
	if err != nil {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	// The Origin was already checked for an exact match above. Specified explicitly because the library's default
	// comparison does not match when Host has :443
	// The client offers WSProtocol together with the binding ("y2-binding.<value>"); only WSProtocol is echoed back.
	// The connection outlives the HTTP read/write timeouts, so clear the deadlines they set before hijacking it
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{u.Host}, Subprotocols: []string{auth.WSProtocol}})
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	conn := newConnID()
	ss := &session{sid: sess.ID, ws: ws, ctx: ctx, cancel: cancel, conn: conn, remote: r.RemoteAddr, local: localAddr(r),
		started: time.Now(), wsClose: -1,
		log: s.log.With("client", r.RemoteAddr, "session", audit.Ref(sess.ID), "conn", conn)}

	// Replace the existing session only after the new connection is authenticated (so that control works even if the
	// old connection lingers after a reload)
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		cancel()
		ws.Close(websocket.StatusGoingAway, "the gateway is shutting down")
		return
	}
	s.sessions.Add(1)
	old := s.cur
	s.cur = ss
	s.clients++
	if s.clients == 1 {
		// Capturing starts anew. The SPS and video parameters of the previous capture are not used
		s.resetProfileLocked()
	}
	ss.idleFrom = ss.started
	if r.URL.Query().Get("resume") != "1" { // a page that connects again by itself is not activity
		if old != nil && old.sid == ss.sid {
			ss.idleFrom = old.active()
		} else if at, ok := s.lastActive[ss.sid]; ok {
			ss.idleFrom = at
		}
	}
	s.mu.Unlock()
	if old != nil {
		old.halt()
	}
	// The login session may have been revoked after it was checked above and before this connection became the current
	// one, which is the only one onSessionRevoked looks at
	if _, ok := s.auth.Sessions.Peek(ss.sid); !ok {
		s.onSessionRevoked(ss.sid)
	}
	if r.URL.Query().Get("resume") == "1" {
		s.resume(ss)
	} else if s.stoppedReason() != "" {
		ss.log.Info("screen sharing was stopped on the host; it stays stopped until a client asks for it")
	}
	s.setScreen(ss, screenSize(r.URL.Query().Get("screen")))
	s.updateCapture()
	// A switch of the committed-text input method is valid only for the session. A new session goes back to the
	// default (the device default client-text-method)
	if s.link != nil && s.link.Status().Hello.Has(ipc.CapTextMethodSelect) {
		// Do not use the method reported in the previous session (learn it again from text_method in the helper's reply)
		s.mu.Lock()
		s.textMethod = nil
		s.textMethodNow.Store("")
		s.mu.Unlock()
		if err := s.link.Send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: s.liveNow().Client.TextMethod}); err != nil {
			ss.log.Warn("cannot reset the committed-text input method to the default", "err", err)
		}
	}
	if old == nil && s.helperHas(ipc.CapInputCounts) {
		// Start this connection's counts from zero (the reply is discarded). When replacing a session, the old one's
		// disconnect asks for the counts instead, so its input is not lost
		if _, err := s.counts.request(s.link.Send, false); err != nil {
			ss.log.Warn("cannot reset the helper's input counts", "err", err)
		}
	}
	if old != nil {
		old.log.Info("closing the existing session because a new client connected")
		s.audit.Write("session_replaced", map[string]any{"old_session": audit.Ref(old.sid), "new_session": audit.Ref(ss.sid), "remote": r.RemoteAddr,
			"old_conn": old.conn, "new_conn": ss.conn})
		old.end("replaced")
		old.send(signalMsg{Type: "error", Message: "disconnected because another client connected", Code: "replaced"})
		old.cancel()
	}
	ss.log.Info("client connected")
	s.audit.Write("client_connected", map[string]any{"session": audit.Ref(ss.sid), "conn": conn, "remote": r.RemoteAddr,
		"started": ss.started.UTC().Format(time.RFC3339Nano)})

	defer func() {
		cancel()
		p := ss.peer()
		if p != nil {
			ss.log.Info("session statistics", "stats", p.Stats())
			p.Close() // if any input is still pressed, send release_all to the helper
		}
		s.rememberActive(ss)
		// Ask the helper for its counts before this session stops being the current one, so that a reset by the next
		// connection is queued after this request
		var countsCh chan ipc.InputCounts
		helperCounts := p != nil && s.helperHas(ipc.CapInputCounts)
		if helperCounts {
			var err error
			if countsCh, err = s.counts.request(s.link.Send, true); err != nil {
				ss.log.Warn("cannot ask the helper for its input counts", "err", err)
			}
		}
		s.closeSession(ss)
		rec := ss.disconnectRecord(time.Now())
		if p != nil {
			addSessionCounts(rec, p.InputCounts(), helperCounts, waitCounts(countsCh, inputCountsWait), p.ClipCounts())
		}
		s.audit.Write("client_disconnected", rec)
		ss.log.Info("client disconnected", "reason", rec["reason"], "gateway_reason", rec["gateway_reason"],
			"duration_s", rec["duration_s"], "last_client_event", rec["last_client_event"])
		s.mu.Lock()
		s.clients--
		s.mu.Unlock()
		s.updateCapture()
		s.sessions.Done() // shutdown waits until here (it does not wait for the WebSocket closing handshake)
		ws.Close(websocket.StatusNormalClosure, "")
	}()
	go s.watchSession(ss)

	for {
		var m signalMsg
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			ss.wsEndReason(err)
			return
		}
		switch m.Type {
		case "offer":
			if ss.peer() != nil {
				ss.end("duplicate_offer")
				ss.send(signalMsg{Type: "error", Message: "only one offer is allowed per session"})
				return
			}
			// SDP is accepted only from the authenticated /ws (DTLS binding; docs/ARCHITECTURE.md)
			if err := s.startPeer(ss, m.SDP, m.InputHold); err != nil {
				ss.log.Warn("failed to handle offer", "err", err)
				ss.end("offer_failed")
				ss.send(signalMsg{Type: "error", Message: "cannot handle the offer"})
				return
			}
		case "candidate":
			p := ss.peer()
			if p == nil || m.Candidate == nil {
				ss.end("bad_candidate")
				return
			}
			ss.log.Debug("client ICE candidate", "candidate", m.Candidate.Candidate)
			if err := p.AddCandidate(*m.Candidate); errors.Is(err, rtc.ErrTooManyCandidates) {
				ss.log.Warn("too many ICE candidates; disconnecting", "max", rtc.MaxCandidates)
				ss.end("bad_candidate")
				return
			} else if err != nil {
				ss.log.Debug("cannot add ICE candidate", "err", err)
			}
		default:
			ss.log.Warn("unknown signaling message; disconnecting", "type_length", len(m.Type))
			ss.end("bad_signal")
			return
		}
	}
}

// watchSession keeps checking that the login session is valid while connected (disconnecting if not) and sends
// statistics to the client. While connected, the session counts as in use, and each check extends its idle expiry
// (the 12-hour absolute expiry is not extended).
func (s *Server) watchSession(ss *session) {
	stats := time.NewTicker(2 * time.Second)
	check := time.NewTicker(30 * time.Second)
	defer stats.Stop()
	defer check.Stop()
	// Idle disconnect (not watched if IdleTimeout is 0)
	live := s.liveNow()
	idle := &idleWatch{timeout: live.IdleTimeout, warn: live.IdleWarn}
	var idleTick <-chan time.Time
	if idle.timeout > 0 {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		idleTick = t.C
	}
	for {
		select {
		case <-ss.ctx.Done():
			return
		case now := <-idleTick:
			if s.checkIdle(ss, idle, now) {
				return
			}
		case <-check.C:
			if _, ok := s.auth.Sessions.Get(ss.sid); !ok {
				ss.log.Info("disconnecting because the login session expired")
				ss.end("session_expired")
				ss.halt()
				ss.send(signalMsg{Type: "error", Message: "the login session expired", Code: "unauthenticated"})
				ss.cancel()
				return
			}
		case <-stats.C:
			if p := ss.peer(); p != nil {
				st := p.Stats()
				p.SendControl(map[string]any{"type": "stats", "video_dropped": st.VideoDropped,
					"motion_dropped": st.MotionDropped, "input_dropped": st.InputDropped, "seq_errors": st.SeqErrors})
			}
		}
	}
}

// active returns the time of the last input, or before any input over this connection the time the idle time counts
// from: the last input of the same login session over an earlier connection, or the time this one was accepted.
func (ss *session) active() time.Time {
	if p := ss.peer(); p != nil && p.LastInput().After(ss.idleFrom) {
		return p.LastInput()
	}
	return ss.idleFrom
}

// rememberActive keeps the last activity of the connection's login session for its next connection.
func (s *Server) rememberActive(ss *session) {
	at := ss.active()
	s.mu.Lock()
	known := slices.Collect(maps.Keys(s.lastActive))
	s.mu.Unlock()
	var ended []string
	for _, sid := range known {
		// Without mu: Peek reports an expired session to onSessionRevoked, which takes it
		if _, ok := s.auth.Sessions.Peek(sid); !ok {
			ended = append(ended, sid)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sid := range ended {
		delete(s.lastActive, sid)
	}
	if s.lastActive == nil {
		s.lastActive = map[string]time.Time{}
	}
	if at.After(s.lastActive[ss.sid]) {
		s.lastActive[ss.sid] = at
	}
}

// checkIdle checks the idle time and warns, withdraws the warning or disconnects. Returns true if it disconnected.
func (s *Server) checkIdle(ss *session, w *idleWatch, now time.Time) bool {
	p := ss.peer()
	last := ss.active()
	act, remaining := w.step(now, last)
	switch act {
	case idleWarn:
		ss.log.Info("warning the client of an upcoming idle disconnect", "remaining_s", math.Ceil(remaining.Seconds()))
		if p != nil {
			p.SendControl(idleWarningMsg(remaining, w.timeout))
		}
	case idleClear:
		ss.log.Info("idle disconnect canceled because input arrived after the warning")
		if p != nil {
			p.SendControl(map[string]any{"type": "idle_cleared"})
		}
	case idleExpire:
		ss.log.Info("disconnecting due to inactivity", "idle_timeout", w.timeout.String())
		ss.end("idle") // reason and gateway_reason of client_disconnected in the audit log are idle
		ss.halt()
		ss.send(signalMsg{Type: "error", Message: "disconnected after " + idleMinutes(w.timeout) + " of inactivity", Code: "idle"})
		// The login session ends too, so connecting again needs the passkey (a device left unattended cannot be
		// picked up again with the cookie alone)
		if s.auth.Sessions.Revoke(ss.sid) {
			s.audit.Write("session_ended", map[string]any{"session": audit.Ref(ss.sid), "reason": "idle"})
			ss.log.Info("ended the login session after the idle disconnect")
		}
		ss.cancel()
		return true
	}
	return false
}

// newConnID creates a connection identifier (8 random hex digits).
func newConnID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) startPeer(ss *session, offer string, inputHold bool) error {
	ref := audit.Ref(ss.sid)
	var p *rtc.Peer
	plid := s.profileLevelID(ss)
	ss.log.Info("profile-level-id used for H.264 negotiation", "profile_level_id", plid, "level", rtc.LevelName(plid))
	engine := s.engineFor(ss)
	if engine == nil {
		return errors.New("the allowed network is not present")
	}
	var onTerminal func(*rtc.TermChannel)
	if s.cfg.ShellSocket != "" {
		onTerminal = func(ch *rtc.TermChannel) { s.runTerminal(ss, ch) }
	}
	p, err := engine.NewPeerH264(plid, s.link, ss.log, rtc.Hooks{
		OnTerminal:  onTerminal,
		OnCandidate: func(c webrtc.ICECandidateInit) { ss.send(signalMsg{Type: "candidate", Candidate: &c}) },
		OnState: func(st webrtc.PeerConnectionState) {
			ss.mu.Lock()
			ss.peerState = st.String()
			ss.mu.Unlock()
			switch st {
			case webrtc.PeerConnectionStateDisconnected:
				// The client went silent (network lost, device asleep). It may come back within the ICE timeout, but
				// nothing may stay held down on the host until then
				if p := ss.peer(); p != nil {
					p.ReleaseAll("client not responding")
				}
			case webrtc.PeerConnectionStateFailed:
				ss.end("webrtc_failed") // ICE responses stopped (paused by switching apps, network dropped, etc.)
				ss.cancel()
			case webrtc.PeerConnectionStateClosed:
				ss.end("webrtc_closed") // DTLS was closed (the client's pc.close etc.)
				ss.cancel()
			}
		},
		OnICEState: func(st webrtc.ICEConnectionState) {
			ss.mu.Lock()
			ss.iceState = st.String()
			ss.mu.Unlock()
		},
		TextMethod: func() string {
			m, _ := s.textMethodNow.Load().(string)
			return m
		},
		HelperCounts: func() bool { return s.helperHas(ipc.CapInputCounts) },
		ClipPolicy:   s.clipServerPolicy,
		OnClientEvent: func(ev string) {
			ss.clientEvent(ev)
			if !rtc.IsCloseEvent(ev) {
				// Connect reasons and page visibility changes (disconnect reasons go into client_disconnected)
				s.audit.Write("client_event", map[string]any{"session": ref, "conn": ss.conn, "name": ev})
			}
		},
		OnControlOpen: func() {
			p.SendControl(s.helperStatusMsg())
			s.mu.Lock()
			vi := s.videoInfo
			s.mu.Unlock()
			if vi != nil {
				p.SendControl(videoInfoMsg(vi))
			}
			s.mu.Lock()
			tm := s.textMethod
			s.mu.Unlock()
			if tm != nil {
				p.SendControl(textMethodMsg(tm))
			}
			s.mu.Lock()
			sp := s.scrollPref
			s.mu.Unlock()
			if sp != nil {
				p.SendControl(scrollPrefMsg(sp))
			}
			s.mu.Lock()
			scene := s.inputScene
			blocked, noLock := s.inputBlocked, s.noLock
			s.mu.Unlock()
			if noLock != "" {
				p.SendControl(noLockMsg(noLock))
			}
			if scene != "" {
				p.SendControl(inputSceneMsg(scene))
			}
			if blocked {
				p.SendControl(inputBlockedMsg(true))
			}
			if r := s.noPicture.Load(); r != nil {
				p.SendControl(noPictureMsg(*r))
			}
			if r := s.stoppedReason(); r != "" {
				s.tellStopped(ss.sid, r, p.SendControlArrived)
			}
			s.cursor.controlOpen()
		},
		OnSound:      func(on bool) { s.onSound(ss, on) },
		OnScreen:     func(w, h int) { s.setScreen(ss, [2]int{w, h}) },
		OnWatchField: func() { s.askField(false) },
		OnCursorOpen: s.cursor.cursorOpen,
		OnResumeTimeout: func() { // the page connects again by itself
			ss.end("input_resume_timeout")
			ss.cancel()
		},
		OnReleaseAll: func(reason string) {
			s.audit.Write("release_all", map[string]any{"session": ref, "reason": reason})
		},
		OnDTLS: func(remote, offered string, match bool) {
			// Record the fingerprint of the established DTLS remote certificate, tied to the login session
			s.audit.Write("dtls_connected", map[string]any{"session": ref, "remote_fingerprint": remote, "offer_fingerprint": offered, "match": match})
		},
	})
	if err != nil {
		return err
	}
	ss.mu.Lock()
	ss.p = p
	ss.mu.Unlock()
	if inputHold { // a page from an older version, still open, does not say so: its input is never held
		p.AllowInputHold()
	}
	if s.lowTrust() {
		p.CopyByTapOnly()
	}
	if s.soundAllowed() {
		p.AllowSound()
	}

	answer, err := p.HandleOffer(offer)
	if err != nil {
		return err
	}
	ss.send(signalMsg{Type: "answer", SDP: answer})
	return nil
}
