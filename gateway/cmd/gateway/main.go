// gateway is the y2-remote gateway. It mediates WebRTC with the browser and IPC with the helper.
// It has no privileges for screen capture or input injection.
//
// Usage:
//
//	gateway [flags]                           start the gateway
//	gateway enroll [--admin | --first] [--label NAME]   ask the running gateway to issue an enrollment token
//	gateway check-idle [-idle-timeout DUR]    check the idle disconnect timing
//	gateway check-config [flags]              print the settings that would take effect, and check them
//	gateway shell-service [flags]             run the service that opens terminals (shell.go; docs/TERMINAL.md)
//	gateway service-layout                  Windows: create (as an elevated administrator) or check the service layout
//
// On Windows the same executable is also the service y2-remote-gateway (service_windows.go).
//
// Configuration files (docs/CONFIGURATION.md): /etc/y2-remote/gateway.conf and then ~/.config/y2-remote/gateway.conf
// are read, and command-line flags override them. With -config <path> only that file is read; with -config none
// none is read. Writing tailscale as the host of -listen or -ice-ip uses the IPv4 address from `tailscale ip -4`
// at startup.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"rsc.io/qr"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/settings"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
	"github.com/jyz002xyz/y2-remote/ipc/crashloop"
)

// defaultWebDir is the default location of the static client. Packages override it with
// -ldflags "-X main.defaultWebDir=/usr/share/y2-remote/web" (when running from source, it is the repository's web).
var defaultWebDir = "web"

// logOutput is where the gateway's log goes: standard error, or the Event Log when it runs as a Windows service.
var logOutput io.Writer = os.Stderr

// baseContext is the context the gateway runs under (besides Ctrl+C and SIGTERM): the Windows service cancels it on a
// stop request.
var baseContext = context.Background

func main() {
	if len(os.Args) > 1 && os.Args[1] == "service-layout" {
		os.Exit(runServiceLayout(os.Args[2:]))
	}
	if handled, code := runAsService(); handled {
		os.Exit(code)
	}
	if len(os.Args) > 1 && os.Args[1] == "enroll" {
		os.Exit(runEnroll(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "check-idle" {
		os.Exit(runCheckIdle(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "networks" {
		os.Exit(runNetworks(os.Args[2:]))
	}
	if len(os.Args) > 1 && (os.Args[1] == "check-config" || os.Args[1] == "doctor") {
		// The rest is parsed exactly like the gateway's own arguments
		checkConfig, checkDoctor = true, os.Args[1] == "doctor"
		rest := os.Args[2:]
		if checkDoctor && len(rest) > 0 && rest[0] == "--json" {
			doctorJSON, rest = true, rest[1:]
		} else if checkDoctor {
			newReport(os.Stdout).private() // first, so that it is there however the command ends
		}
		os.Args = append(os.Args[:1:1], rest...)
		os.Exit(runGateway())
	}
	service := "gateway"
	if len(os.Args) > 1 && os.Args[1] == "shell-service" { // the rest as above
		shellService, service = true, "shell"
		os.Args = append(os.Args[:1:1], os.Args[2:]...)
	}
	end, err := crashloop.Begin(service)
	endRun, crashed = end, err
	code := runGateway()
	endRun()
	os.Exit(code)
}

// endRun notes that this process does not end in a crash (crashloop).
var endRun = func() {}

// crashed is set if the gateway crashed too often to start again (crashloop).
var crashed error

// checkConfig is set by "gateway check-config [flags]": read the configuration files and flags as the gateway would,
// print the settings that would take effect (JSON) and exit, without listening, opening the admin socket or the audit
// log, or touching the pending-settings state.
var checkConfig bool

// checkDoctor is set, with checkConfig, by "gateway doctor [flags]": print findings for people instead (doctor.go).
var checkDoctor bool

// doctorJSON is set by "gateway doctor --json [flags]": print the findings for programs.
var doctorJSON bool

func defaultPaths() (sock, adminSock string) {
	sock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	adminSock, err = ipc.DefaultAdminSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return sock, adminSock
}

func runGateway() int {
	defSock, defAdmin := defaultPaths()
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError) // a mistake in the arguments ends with conffile.ExitCode, too
	listen := flag.String("listen", "127.0.0.1:8443", "HTTP/WebSocket listen address (IP:port on loopback or in the Tailscale address range, or network:port for the network given by -allow-network; -tls-cert/-tls-key are required for non-loopback)")
	icePort := flag.Int("ice-port", 8444, "ICE (UDP/TCP) port")
	iceIP := flag.String("ice-ip", "", "IP used for ICE (loopback or the Tailscale address range; defaults to the -listen IP; only host candidates for that IP are offered)")
	web := flag.String("web", defaultWebDir, "directory of the static client")
	flag.String(conffile.FlagName, "", "configuration file (if given, only that file is read; none reads no file; default "+strings.Join(conffile.Paths("gateway"), " and ")+")")
	hostLayout := flag.String("host-layout", server.DefaultHostLayout, "host keyboard layout (us or jp), used by the key input field to convert characters to keys")
	sock := flag.String("socket", defSock, "helper IPC socket")
	helperTrust := flag.String("helper-trust", server.HelperTrustNormal, "how far the helper is trusted: normal, or low for a helper in another machine that may be taken over (requires -host-layout; nothing copied on the host reaches a device's clipboard without a tap)")
	sound := flag.Bool("sound", true, "let a device listen to what this computer plays, after it is switched on there (never with -helper-trust low)")
	shellOn := flag.Bool("shell", false, "let passkeys that were allowed to (y2-remotectl shell allow) open a terminal on this computer, through the service y2-remote-shell (Linux only)")
	shellLocked := flag.Bool("shell-when-locked", false, "with -shell: also while the desktop is locked or its owner is not logged in to it")
	shellSock := flag.String("shell-socket", "", "socket of the service that opens terminals (default: shell.sock next to the default admin socket)")
	adminSock := flag.String("admin-socket", defAdmin, "admin socket (used by gateway enroll)")
	rpID := flag.String("rp-id", "localhost", "WebAuthn RP ID (with localhost, open http://localhost:<port>)")
	rpName := flag.String("rp-name", "y2-remote", "WebAuthn RP display name")
	tlsCert := flag.String("tls-cert", tlscert.DefaultCert, "TLS certificate (always used when listening on a non-loopback address; on loopback, TLS is used only when set explicitly; updates are reloaded automatically)")
	tlsKey := flag.String("tls-key", tlscert.DefaultKey, "TLS private key (must be readable by the "+tlscert.Group+" group)")
	credDir := flag.String("cred-dir", "", "credential directory (default $XDG_CONFIG_HOME/y2-remote/credentials)")
	auditPath := flag.String("audit-log", "", "audit log (default $XDG_STATE_HOME/y2-remote/audit.log)")
	debug := flag.Bool("debug", false, "enable debug logging")
	devSelftest := flag.Bool("dev-selftest", false, "development and CI only: let the browser client run its built-in selftests (URL fragment #selftest); command line only, never in a configuration file")
	idleTimeout := flag.Duration("idle-timeout", server.DefaultIdleTimeout, "disconnect when there is no input from the client (including pointer movement) for this long (0 disables; minimum "+server.MinIdleTimeout.String()+")")
	idleWarn := flag.Duration("idle-warn", server.DefaultIdleWarn, "how long before an idle disconnect the client is warned (capped at half of -idle-timeout)")
	var allowHosts multiFlag
	flag.Var(&allowHosts, "allow-host", "Host name to allow in addition to the listen address and localhost (repeatable; in the serve setup use the MagicDNS name with Origin https://<name>; with direct TLS https://<name>:<port>)")
	var allowNetwork multiFlag
	flag.Var(&allowNetwork, "allow-network", "network to listen on with -listen network:<port> (Linux only; \"y2-remote-gateway networks\" prints the value for the networks this computer is on): a VPN as \"10.8.0.0/24 if:wg0\", Wi-Fi as \"192.168.1.0/24 nm:<uuid>\", wired as \"192.168.1.0/24 nm:<uuid> router:<mac>\"; the gateway listens only while that network is certainly there, and accepts only peers in the range")
	alsoListen := flag.String("also-listen", "", "network: listen on the network given by -allow-network as well, on the same ports, when -listen is on Tailscale (Linux only)")
	// Defaults for per-device settings (used for items the device has not changed; docs/SETTINGS.md)
	flag.Bool("client-low-latency", server.DefaultClientDefaults.LowLatency, "device default: low-latency playback")
	flag.Bool("client-cursor-local", server.DefaultClientDefaults.CursorLocal, "device default: draw the host cursor locally")
	flag.Bool("client-hud-details", server.DefaultClientDefaults.HUDDetails, "device default: keep the HUD details open")
	flag.String("client-text-method", server.DefaultClientDefaults.TextMethod, "device default: how committed text is entered (ibus or clipboard; reset to this on each connection)")
	flag.String("client-language", server.DefaultClientDefaults.Language, "device default: UI language of the browser client (auto = follow the browser, en or ja)")
	// Clipboard sharing (docs/CLIPBOARD.md section 3; applied without a restart)
	clipDefaults := settings.ClipDefaults()
	flag.String("clipboard-to-host", clipDefaults["clipboard-to-host"], "clipboard kinds the device may send to the host: comma-separated text,image,file, or none (off)")
	flag.String("clipboard-to-client", clipDefaults["clipboard-to-client"], "clipboard kinds the device may receive from the host: comma-separated text,image,file, or none (off)")
	flag.String("clipboard-max-text", clipDefaults["clipboard-max-text"], "largest clipboard text (1KiB to 16MiB; units B, KiB, MiB, GiB)")
	flag.String("clipboard-max-image", clipDefaults["clipboard-max-image"], "largest clipboard image (64KiB to 256MiB)")
	flag.String("clipboard-max-file", clipDefaults["clipboard-max-file"], "largest file shared through the clipboard (1MiB to 4GiB)")
	flag.String("clipboard-max-files", clipDefaults["clipboard-max-files"], "most files per clipboard transfer (1 to 100)")
	flag.String("clipboard-max-total", clipDefaults["clipboard-max-total"], "most bytes per clipboard transfer, all files together (1MiB to 16GiB)")
	flag.String("clipboard-rate", clipDefaults["clipboard-rate"], "clipboard transfer rate (256KiB/s to 100MiB/s)")
	trial := flag.Duration("settings-trial", settings.DefaultTrial, "how long before a settings change that needs a restart is reverted unless confirmed ("+settings.MinTrial.String()+" to "+settings.MaxTrial.String()+")")

	// The log level is decided after reading the configuration files and flags (the logger is created first so
	// earlier errors can be logged too)
	var level slog.LevelVar
	log := slog.New(slog.NewTextHandler(logOutput, &slog.HandlerOptions{Level: &level}))
	if conffile.OldUnit() {
		log.Warn(conffile.OldUnitNotice)
	}
	if conffile.SandboxOff() {
		log.Warn(conffile.SandboxOffNotice)
	}

	// The file settings changes are written to, and the pending-confirmation state (decided before reading the
	// configuration files, so a pending change can be reverted even if they cannot be read)
	writePath, layerSpecs := configLayers()
	stateDir, err := settings.StateDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "refusing to start:", err)
		return conffile.ExitCode
	}
	var aud *audit.Log
	defer func() {
		if aud != nil {
			aud.Close()
		}
	}()
	restartCh := make(chan struct{}, 1)
	var cancelRun context.CancelFunc = func() {}
	requestRestart := func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
		cancelRun()
	}
	mopt := settings.Options{
		WritePath: writePath, StateDir: stateDir, Trial: settings.DefaultTrial, Version: version,
		Audit: func(ev string, f map[string]any) {
			if aud != nil {
				aud.Write(ev, f)
			}
		},
		ResolveTailscale: resolveTailscale,
		LoadCert:         func(c, k string) error { _, err := tlscert.Load(c, k, time.Now()); return err },
		Restart:          requestRestart,
		Log:              log.With("component", "settings"),
	}
	// fail handles a startup failure. If there is a change pending confirmation, it is reverted and the gateway restarts
	var mgr *settings.Manager
	fail := func(code int, msg string, err error) int {
		log.Error(msg, "err", err)
		if checkConfig || shellService {
			return code
		}
		if mgr == nil {
			mgr = settings.New(mopt)
			if mgr.Begin() == settings.StartRestart {
				return reexec(log)
			}
		}
		if mgr.StartFailed(fmt.Errorf("%s: %w", msg, err)) {
			return reexec(log)
		}
		return code
	}
	// openAudit uses its own error variable so that calling it does not overwrite the caller's err
	openAudit := func() error {
		if aud != nil || checkConfig || shellService {
			return nil
		}
		p := *auditPath
		if p == "" {
			var perr error
			if p, perr = audit.DefaultPath(); perr != nil {
				return perr
			}
		}
		a, oerr := audit.Open(p)
		if oerr != nil {
			return oerr
		}
		aud = a
		return nil
	}

	// openAuditEarly is for a start that ends before the settings were read, or because they cannot be: the audit log is
	// where they say all the same, wherever in them the mistake is
	openAuditEarly := func() {
		v, ok := conffile.Explicit(os.Args[1:], "audit-log")
		if vals := conffile.Peek("gateway", os.Args[1:], "audit-log"); !ok && len(vals) > 0 {
			v = vals[len(vals)-1]
		}
		if *auditPath = v; openAudit() != nil {
			*auditPath = ""
			_ = openAudit()
		}
	}

	// Before anything that the file says is used, the place of the audit log included
	ofService := conffile.ServiceWritten("gateway", os.Args[1:])
	if ofService != "" && !checkConfig {
		fmt.Fprintf(os.Stderr, "refusing to start: %s belongs to the service y2-remote-gateway; start that service, or give a file of your own with -config\n", ofService)
		return conffile.ExitCode
	}
	if crashed != nil { // because of a change that is pending, perhaps: then it starts again with the settings before
		openAuditEarly()
		if aud != nil {
			aud.Write("crash_limit", map[string]any{"crashes": crashloop.Limit, "minutes": int(crashloop.Window.Minutes())})
		}
		return fail(conffile.ExitCode, "not starting again", crashed)
	}
	confFiles, err := conffile.Load(flag.CommandLine, "gateway", os.Args[1:])
	if err != nil {
		openAuditEarly()
		return fail(conffile.ExitCode, "refusing to start", err)
	}
	if err := flag.CommandLine.Parse(os.Args[1:]); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return conffile.ExitCode
	}
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", flag.Args())
		return conffile.ExitCode
	}
	if *debug {
		level.Set(slog.LevelDebug)
	}
	if *devSelftest {
		if _, ok := conffile.CommandLineValues(os.Args[1:], boolFlags())["dev-selftest"]; !ok {
			_ = openAudit()
			return fail(conffile.ExitCode, "refusing to start", fmt.Errorf("dev-selftest can only be given on the command line"))
		}
		log.Warn("development selftests are enabled (-dev-selftest); do not use this for normal operation")
	}
	if err := settings.ValidateTrial(*trial); err != nil {
		fmt.Fprintln(os.Stderr, "refusing to start:", err)
		return conffile.ExitCode
	}
	if checkConfig {
		return printConfig(confFiles, allowHosts, allowNetwork, ofService != "")
	}
	if shellService {
		// The gateway checks these settings, too; here they decide which Origins are accepted
		addr := *listen
		if *alsoListen == "" {
			if addr, err = resolveTailscale(addr, true); err != nil {
				return fail(1, "cannot start (-listen)", err)
			}
		}
		explicit := map[string]bool{}
		flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
		cert, key := tlsFiles(addr, *tlsCert, *tlsKey, explicit["tls-cert"] || explicit["tls-key"])
		return runShellService(shellConfig{on: *shellOn, whenLocked: *shellLocked, socket: *shellSock, credDir: *credDir,
			server: server.Config{Listen: addr, ICEPort: *icePort, AllowHosts: allowHosts, RPID: *rpID, TLSCert: cert, TLSKey: key,
				AllowNetwork: allowNetwork, AlsoListen: *alsoListen}}, log.With("component", "shell"))
	}
	if err := openAudit(); err != nil {
		return fail(1, "refusing to start (audit log)", err)
	}
	// Held until this process ends or restarts itself, so that y2-remotectl recover does not change the settings file
	// under a running gateway. Not being able to hold it is no reason not to run
	if held, err := settings.Hold(stateDir); err != nil {
		log.Warn("cannot mark the state directory as in use", "err", err)
	} else {
		defer held.Close()
	}
	log.Info("configuration files", "files", confFiles)
	for _, w := range conffile.DirWarnings(confFiles) {
		log.Warn("configuration file directory is not private", "detail", w)
	}

	// Build the settings manager from the value layers (defaults, configuration files, command line)
	mopt.Trial = *trial
	mopt.AllowNetwork, mopt.AlsoListen = allowNetwork, *alsoListen
	mopt.HelperTrust = *helperTrust
	mopt.Defaults = map[string]string{}
	for _, k := range settings.Keys() {
		if f := flag.Lookup(k); f != nil {
			mopt.Defaults[k] = f.DefValue
		}
	}
	mopt.Defaults["allow-host"] = ""
	if mopt.Layers, err = readLayers(layerSpecs); err != nil {
		return fail(conffile.ExitCode, "refusing to start", err)
	}
	mopt.Layers = append(mopt.Layers, settings.Layer{Source: settings.SourceCommandLine,
		Values: conffile.CommandLineValues(os.Args[1:], boolFlags())})
	mgr = settings.New(mopt)
	if mgr.Begin() == settings.StartRestart {
		return reexec(log)
	}
	for _, k := range validatedKeys() {
		if err := settings.ValidateValue(k, flag.Lookup(k).Value.String()); err != nil {
			return fail(conffile.ExitCode, "refusing to start", fmt.Errorf("-%s: %w", k, err))
		}
	}

	// With -also-listen the gateway starts without Tailscale, and looks for its address while running
	if *alsoListen == "" {
		if *listen, err = resolveTailscale(*listen, true); err != nil {
			return fail(1, "cannot start (-listen)", err)
		}
		if *iceIP, err = resolveTailscale(*iceIP, false); err != nil {
			return fail(1, "cannot start (-ice-ip)", err)
		}
		if err := checkTailnet(*listen, *iceIP); err != nil {
			return fail(1, "refusing to start", err)
		}
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	*tlsCert, *tlsKey = tlsFiles(*listen, *tlsCert, *tlsKey, explicit["tls-cert"] || explicit["tls-key"])

	idleT, idleW, err := server.EffectiveIdle(*idleTimeout, *idleWarn)
	if err != nil {
		return fail(conffile.ExitCode, "refusing to start", err)
	}
	// What is wrong with the values themselves does not get better by trying again; what is missing now (Tailscale, a
	// network, a certificate) may come back, and ends with 1 (server.New)
	plan, err := server.MakePlan(server.Config{Listen: *listen, ICEPort: *icePort, ICEIP: *iceIP, AllowHosts: allowHosts, RPID: *rpID,
		TLSCert: *tlsCert, TLSKey: *tlsKey, AllowNetwork: allowNetwork, AlsoListen: *alsoListen})
	if err == nil {
		err = plan.CheckOS(runtime.GOOS)
	}
	if err != nil {
		return fail(conffile.ExitCode, "refusing to start", err)
	}
	if err := server.CheckHelperTrust(*helperTrust, explicit["host-layout"]); err != nil {
		return fail(conffile.ExitCode, "refusing to start", err)
	}
	if _, onNetwork, _ := server.NetworkListenPort(*listen); !onNetwork && *alsoListen == "" && len(allowNetwork) > 0 {
		log.Warn("allow-network is not used because listen is not network:<port> and also-listen is not network")
	}
	log.Info("idle disconnect", "setting", server.DescribeIdle(idleT, idleW))
	if fi, err := os.Stat(*web); err != nil || !fi.IsDir() {
		return fail(1, "refusing to start", fmt.Errorf("web directory not found (set it with -web): %s", *web))
	}

	shellPath := ""
	if *shellOn {
		if shellPath, err = shell.SocketPath(*shellSock); err != nil {
			return fail(conffile.ExitCode, "refusing to start", err)
		}
		go checkShellService(shellPath, *shellLocked, log)
	} else if *shellLocked {
		log.Warn("shell-when-locked is not used because shell is off")
	}

	s, err := server.New(server.Config{
		ShellSocket: shellPath,
		Listen:      *listen, ICEPort: *icePort, ICEIP: *iceIP, WebDir: *web, Socket: *sock, AdminSocket: *adminSock,
		AllowHosts: allowHosts, RPID: *rpID, RPName: *rpName, TLSCert: *tlsCert, TLSKey: *tlsKey,
		CredDir: *credDir, Audit: aud, AllowNetwork: allowNetwork, HelperTrust: *helperTrust, NoSound: !*sound,
		AlsoListen: *alsoListen, TailnetAddr: tailnetAddr(*listen),
		IdleTimeout: idleT, IdleWarn: idleW, HostLayout: *hostLayout,
		DevSelftest:  *devSelftest,
		OnListening:  mgr.Listening,
		Settings:     settingsHooks{mgr, requestRestart},
		AdminHandler: mgr.Handle,
	}, log)
	if err != nil {
		return fail(1, "refusing to start", err)
	}
	mgr.Attach(s, s)
	ctx, stop := signal.NotifyContext(baseContext(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelRun = cancel
	runErr := s.Run(ctx)
	select {
	case <-restartCh:
		if runErr != nil {
			log.Warn("error while stopping before the restart", "err", runErr)
		}
		if aud != nil {
			aud.Close()
			aud = nil
		}
		return reexec(log)
	default:
	}
	if runErr != nil {
		return fail(1, "exiting", runErr)
	}
	return 0
}

// printConfig prints, as JSON, the settings the gateway would run with (after the configuration files and the command
// line, with tailscale resolved and the effective TLS files, idle timing, ICE address and allowed Origins), and checks
// them the way startup does, including reading the TLS certificate. It returns 0 if the gateway could start with them.
// ofService: another account wrote them (conffile.ServiceWritten), so only files on this computer are opened.
func printConfig(confFiles []string, allowHosts, allowNetwork []string, ofService bool) int {
	mayOpen := func(paths ...string) error {
		if !ofService {
			return nil
		}
		for _, p := range paths {
			if err := checkLocalPath(p); err != nil {
				return fmt.Errorf("not opened, because the gateway's service account can write the settings: %w", err)
			}
		}
		return nil
	}
	values := map[string]any{}
	flag.VisitAll(func(f *flag.Flag) {
		if f.Name == conffile.FlagName {
			return
		}
		values[f.Name] = f.Value.String()
	})
	if allowHosts == nil {
		allowHosts = []string{}
	}
	values["allow-host"] = allowHosts
	values["allow-network"] = append([]string{}, allowNetwork...)
	out := map[string]any{"config_files": confFiles, "settings": values}
	code := 0
	var firstErr error
	doc := &doctor{report: newReport(os.Stdout), now: time.Now(), lookup: net.DefaultResolver.LookupHost, ufwConf: "/etc/ufw/ufw.conf",
		tailnet: tailnetAddr(flag.Lookup("listen").Value.String())}
	doc.json = doctorJSON
	problem := func(err error) {
		out["error"] = err.Error()
		code, firstErr = 1, err
	}
	get := func(k string) string { return flag.Lookup(k).Value.String() }
	for _, k := range validatedKeys() {
		if err := settings.ValidateValue(k, get(k)); err != nil && code == 0 {
			problem(fmt.Errorf("-%s: %w", k, err))
		}
	}
	listen, iceIP, both := get("listen"), get("ice-ip"), get("also-listen") != ""
	if !both { // as at startup
		var err error
		if listen, err = resolveTailscale(listen, true); err != nil && code == 0 {
			problem(err)
		}
		if iceIP, err = resolveTailscale(iceIP, false); err != nil && code == 0 {
			problem(err)
		}
		if err := checkTailnet(listen, iceIP); err != nil && code == 0 {
			problem(err)
		}
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	cert, key := tlsFiles(listen, get("tls-cert"), get("tls-key"), explicit["tls-cert"] || explicit["tls-key"])
	if err := server.CheckHelperTrust(get("helper-trust"), explicit["host-layout"]); err != nil && code == 0 {
		problem(err)
	}
	idleTimeout, _ := time.ParseDuration(get("idle-timeout"))
	idleWarn, _ := time.ParseDuration(get("idle-warn"))
	idleT, idleW, err := server.EffectiveIdle(idleTimeout, idleWarn)
	if err != nil && code == 0 {
		problem(err)
	}
	icePort, _ := strconv.Atoi(get("ice-port"))
	eff := map[string]any{"listen": listen, "tls_cert": cert, "tls_key": key, "tls": cert != "",
		"idle_timeout": idleT.String(), "idle_warn": idleW.String()}
	if code == 0 {
		plan, err := server.MakePlan(server.Config{Listen: listen, ICEPort: icePort, ICEIP: iceIP, AllowHosts: allowHosts,
			RPID: get("rp-id"), TLSCert: cert, TLSKey: key, AllowNetwork: allowNetwork, AlsoListen: get("also-listen")})
		if err == nil {
			err = plan.CheckOS(runtime.GOOS)
		}
		if err != nil {
			problem(err)
		} else {
			eff["origins"] = plan.Origins
			doc.plan, doc.icePort = plan, icePort
			if checkDoctor {
				// It looks at the network itself
			} else if plan.Network == nil {
				eff["ice"] = net.JoinHostPort(plan.ICEIP.String(), strconv.Itoa(icePort))
			} else {
				// Whether it could listen now. A network that is not there is no error: the gateway waits for it
				eff["ice"] = server.NetworkHost + ":" + strconv.Itoa(icePort)
				n := map[string]any{"allowed": plan.Network.String(), "state": "present"}
				if st, err := plan.Network.Check(); err != nil {
					n["state"] = err.Error()
				} else {
					n["address"] = st.Addr.String()
				}
				eff["network"] = n
				if plan.Tailnet {
					tn := map[string]any{"state": "present"}
					if ip, err := tailnetAddr(listen)(); err != nil {
						tn["state"] = err.Error()
					} else {
						tn["address"] = ip.String()
					}
					eff["tailscale"] = tn
				}
			}
		}
	}
	if code == 0 && cert != "" {
		if err := mayOpen(cert, key); err != nil {
			problem(err)
		} else if c, err := tlscert.Load(cert, key, time.Now()); err != nil {
			problem(err)
		} else if doc.cert = c; c.Leaf != nil {
			eff["tls_names"] = c.Leaf.DNSNames
			eff["tls_not_after"] = c.Leaf.NotAfter.UTC().Format(time.RFC3339)
		}
	}
	if err := mayOpen(get("web")); err != nil {
		if code == 0 {
			problem(err)
		}
	} else if fi, err := os.Stat(get("web")); (err != nil || !fi.IsDir()) && code == 0 {
		problem(fmt.Errorf("web directory not found: %s", get("web")))
	}
	if checkDoctor {
		return runDoctor(firstErr, doc)
	}
	// What a logged-in client receives from /api/session (host_layout and client_defaults), so a comparison of two
	// setups also covers the values the browser gets. When host-layout is not configured, the running gateway uses
	// the layout the helper finds on the host instead ("host_layout_source": "helper if found, otherwise default")
	b := func(k string) bool { v, _ := strconv.ParseBool(get(k)); return v }
	client := map[string]any{"host_layout": get("host-layout"), "host_layout_source": "config",
		"client_defaults": server.ClientDefaults{LowLatency: b("client-low-latency"), CursorLocal: b("client-cursor-local"),
			HUDDetails: b("client-hud-details"), TextMethod: get("client-text-method"), Language: get("client-language")}}
	if !explicit["host-layout"] {
		client["host_layout_source"] = "helper if found, otherwise default"
	}
	// The server's clipboard policy as the client receives it (clip_policy; both lists are sent empty while the helper
	// cannot share the clipboard)
	if pol, err := settings.ClipPolicyFrom(get); err == nil {
		client["clipboard"] = pol
	}
	eff["client"] = client
	out["effective"] = eff
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(out)
	return code
}

// validatedKeys are the settings whose flag values are checked at startup (and by check-config) with the same rules
// as a change through the admin socket.
func validatedKeys() []string {
	return append([]string{"client-text-method", "client-language", "host-layout"}, settings.ClipKeys...)
}

// version is the version shown in status (packages override it with -ldflags "-X main.version=...").
var version = "dev"

// settingsHooks connects confirm/revert requests from clients to the settings manager.
type settingsHooks struct {
	m       *settings.Manager
	restart func()
}

func (h settingsHooks) TrialDeadline() (time.Time, bool) { return h.m.TrialDeadline() }
func (h settingsHooks) RevertFailed() bool               { return h.m.RevertFailed() }
func (h settingsHooks) Edited() bool                     { return h.m.Edited() }
func (h settingsHooks) Confirm(by string) error          { return h.m.Confirm(by) }

func (h settingsHooks) RevertAndRestart(by string) error {
	if err := h.m.Revert(by); err != nil {
		return err
	}
	// Restart after the HTTP response has been returned
	time.AfterFunc(300*time.Millisecond, h.restart)
	return nil
}

// layerSpec is a configuration file to read and the name of its layer.
type layerSpec struct{ source, path string }

// configLayers returns the configuration files (layers) to read and the file settings changes are written to
// (same rules as conffile.Load).
func configLayers() (writePath string, specs []layerSpec) {
	if p, ok := conffile.ExplicitPath(os.Args[1:]); ok {
		if p == conffile.None || p == "" {
			return "", nil
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return p, []layerSpec{{settings.SourceFile, p}}
	}
	paths := conffile.Paths("gateway")
	specs = append(specs, layerSpec{settings.SourceSystem, paths[0]})
	if len(paths) > 1 {
		specs = append(specs, layerSpec{settings.SourceUser, paths[1]})
		writePath = paths[1]
	}
	return writePath, specs
}

func readLayers(specs []layerSpec) ([]settings.Layer, error) {
	var out []settings.Layer
	for _, sp := range specs {
		entries, err := conffile.ParseFile(sp.path)
		if err != nil {
			return nil, err
		}
		l := settings.Layer{Source: sp.source, Path: sp.path, Values: map[string][]string{}}
		for _, e := range entries {
			l.Values[e.Key] = append(l.Values[e.Key], e.Value)
		}
		out = append(out, l)
	}
	return out, nil
}

// boolFlags returns the boolean flags (they take no separate value on the command line).
func boolFlags() map[string]bool {
	m := map[string]bool{}
	flag.VisitAll(func(f *flag.Flag) {
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			m[f.Name] = true
		}
	})
	return m
}

// ExitRestartFailed is the exit code when the gateway cannot re-execute itself (Restart=always in the user unit
// starts it again).
const ExitRestartFailed = 75

// reexec re-executes itself in the same process (rereading the configuration files; the PID does not change, so the
// systemd unit keeps running).
func reexec(log *slog.Logger) int {
	if d, err := time.ParseDuration(os.Getenv("Y2_TEST_RESTART_DELAY")); err == nil && d > 0 && d <= 10*time.Second {
		// For tests: wait before starting with the new settings (the test occupies the port meanwhile)
		log.Info("waiting before restart (Y2_TEST_RESTART_DELAY)", "delay", d)
		time.Sleep(d)
	}
	exe, err := os.Executable()
	if err == nil {
		log.Info("restarting the gateway")
		endRun()
		err = syscall.Exec(exe, os.Args, os.Environ())
	}
	log.Error("cannot restart the gateway; exiting so the user unit restarts it", "err", err, "exit", ExitRestartFailed)
	return ExitRestartFailed
}

// tailscaleCmd is run instead of the tailscale command if it is set (tests only).
var tailscaleCmd []string

// runTailscale returns what the tailscale command prints.
func runTailscale(ctx context.Context, args ...string) ([]byte, error) {
	if tailscaleCmd != nil {
		return exec.CommandContext(ctx, tailscaleCmd[0], tailscaleCmd[1:]...).Output()
	}
	p, err := tailscaleProgram()
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, p, args...).Output()
}

// resolveTailscale replaces a value whose host is tailscale (tailscale:<port> for -listen, tailscale for -ice-ip)
// with the first address from `tailscale ip -4`. Other values are returned unchanged.
// It fails if Tailscale is not running yet, and the user unit retries (after 1 to 10 seconds).
func resolveTailscale(v string, withPort bool) (string, error) {
	return resolveTailscaleContext(context.Background(), v, withPort)
}

// tailnetAddr returns a function that looks up the Tailscale address of listen and checks that it belongs to Tailscale
// (used with also-listen, while the gateway runs).
func tailnetAddr(listen string) func() (net.IP, error) {
	return tailnetAddrIn(listen, server.SystemInterfaces)
}

func tailnetAddrIn(listen string, interfaces func() ([]server.Interface, error)) func() (net.IP, error) {
	return func() (net.IP, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v, err := resolveTailscaleContext(ctx, listen, true)
		if err != nil {
			return nil, err
		}
		ip, _, err := server.ValidateListen(v)
		if err != nil {
			return nil, err
		}
		ifs, err := interfaces()
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(ifs, func(i server.Interface) bool { return slices.ContainsFunc(i.Addrs, ip.Equal) }) {
			return nil, fmt.Errorf("this computer does not have the address %s now", ip)
		}
		if in := server.ForeignHolder(ip, ifs); in != "" {
			return nil, fmt.Errorf("the address %s belongs to the network interface %s; with also-listen, Tailscale's must be named tailscale0 or similar", ip, in)
		}
		return ip, nil
	}
}

func resolveTailscaleContext(ctx context.Context, v string, withPort bool) (string, error) {
	host, port := v, ""
	if withPort {
		i := strings.LastIndex(v, ":")
		if i < 0 {
			return v, nil
		}
		host, port = v[:i], v[i:]
	}
	if host != "tailscale" {
		return v, nil
	}
	out, err := runTailscale(ctx, "ip", "-4")
	if err != nil {
		return "", fmt.Errorf("cannot get the Tailscale IPv4 address (waiting for tailscaled to start): %w", err)
	}
	ip, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if ip = strings.TrimSpace(ip); ip == "" {
		return "", fmt.Errorf("no Tailscale IPv4 address")
	}
	return ip + port, nil
}

// checkTailnet checks that the addresses for listening and ICE, where they are in the Tailscale address range, belong
// to Tailscale on this machine. Values that cannot be parsed are left to the validation of the settings.
func checkTailnet(listen, iceIP string) error {
	host, _, _ := net.SplitHostPort(listen)
	for _, s := range []string{host, iceIP} {
		if err := server.CheckTailnetAddr(net.ParseIP(s), server.SystemInterfaces, tailscaleIPs); err != nil {
			return err
		}
	}
	return nil
}

// tailscaleIPs returns the addresses `tailscale ip` prints (none if it fails).
func tailscaleIPs() []net.IP {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := runTailscale(ctx, "ip")
	if err != nil {
		return nil
	}
	var ips []net.IP
	for _, f := range strings.Fields(string(out)) {
		if ip := net.ParseIP(f); ip != nil {
			ips = append(ips, ip)
		}
	}
	return ips
}

// tlsFiles returns the certificate and key for listening on TLS (empty for plain text).
// TLS is used when listening on a non-loopback address (with the certificate at the default location or the given
// one), and on loopback when -tls-cert / -tls-key is given explicitly. The loopback default (local setup, serve
// setup) is plain text
func tlsFiles(listen, cert, key string, explicit bool) (string, string) {
	if explicit {
		return cert, key
	}
	if _, onNetwork, _ := server.NetworkListenPort(listen); onNetwork || strings.HasPrefix(listen, server.TailscaleHost+":") {
		return cert, key
	}
	if ip, _, err := server.ValidateListen(listen); err == nil && !ip.IsLoopback() {
		return cert, key
	}
	return "", ""
}

// runCheckIdle checks the idle disconnect timing (same syntax as -idle-timeout and -idle-warn) and prints the values
// actually used. It returns 2 if they are invalid (used by scripts/service-gateway.sh before passing environment
// variable values; 2026-12-19)
func runCheckIdle(args []string) int {
	fs := flag.NewFlagSet("check-idle", flag.ContinueOnError)
	timeout := fs.Duration("idle-timeout", server.DefaultIdleTimeout, "time without input before disconnecting (0 disables)")
	warn := fs.Duration("idle-warn", server.DefaultIdleWarn, "warning time")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: gateway check-idle [-idle-timeout DURATION] [-idle-warn DURATION]")
		fmt.Fprintln(fs.Output(), "Checks the idle disconnect timing and prints the values actually used (does not start the gateway).")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	t, w, err := server.EffectiveIdle(*timeout, *warn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("idle-timeout=%v idle-warn=%v (%s)\n", t, w, server.DescribeIdle(t, w))
	return 0
}

func runEnroll(args []string) int {
	_, defAdmin := defaultPaths()
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	isAdmin := fs.Bool("admin", false, "issue a token that enrolls an administrator (can list and delete credentials)")
	first := fs.Bool("first", false, "issue a token that enrolls an administrator only if no passkey is registered yet; an earlier token issued with --first is no longer valid")
	label := fs.String("label", "", "label for the passkey to enroll (e.g. phone, security-key)")
	adminSock := fs.String("admin-socket", defAdmin, "the gateway's admin socket")
	asJSON := fs.Bool("json", false, "print the URLs and a QR code of the first one for programs")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: y2-remote-gateway enroll [--admin | --first] [--label NAME] [--json]")
		fmt.Fprintln(fs.Output(), "Asks the running gateway to issue a single-use enrollment token valid for 10 minutes, and prints the enrollment URL.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	r, err := admin.Enroll(*adminSock, *isAdmin, *first, *label)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot issue an enrollment token:", err)
		return 1
	}
	if *asJSON {
		out := map[string]any{"urls": r.URLs, "expires": r.Expires.Unix(), "admin": r.Admin}
		if len(r.URLs) > 0 {
			if out["qr"], err = qrRows(r.URLs[0]); err != nil {
				fmt.Fprintln(os.Stderr, "cannot draw the QR code:", err)
				return 1
			}
		}
		_ = json.NewEncoder(os.Stdout).Encode(out)
		return 0
	}
	kind := "regular"
	if r.Admin {
		kind = "administrator"
	}
	fmt.Printf("Enrollment token issued (%s, RP ID %s, valid until %s, single use)\n", kind, r.RPID, r.Expires.Local().Format(time.DateTime))
	if r.Label != "" {
		fmt.Printf("Label: %s\n", r.Label)
	}
	fmt.Println("Open the following URL in the browser of the device that will register the passkey:")
	for _, u := range r.URLs {
		fmt.Println("  " + u)
	}
	return 0
}

// qrRows draws a QR code, without the margin of 4 modules it needs: one string per row, with 1 for dark.
func qrRows(text string) ([]string, error) {
	q, err := qr.Encode(text, qr.L)
	if err != nil {
		return nil, err
	}
	rows := make([]string, q.Size)
	for y := range rows {
		b := make([]byte, q.Size)
		for x := range b {
			b[x] = '0'
			if q.Black(x, y) {
				b[x] = '1'
			}
		}
		rows[y] = string(b)
	}
	return rows, nil
}

// multiFlag is a string flag that can be given more than once.
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
