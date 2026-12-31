package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// shellService is set by "gateway shell-service [flags]": read the configuration like the gateway, and run the service
// that opens terminals (docs/TERMINAL.md). It is a process of its own (y2-remote-shell.service), which does not listen
// on the network. It is the same program so that both agree on the settings, above all on the allowed Origins.
var shellService bool

type shellConfig struct {
	on, whenLocked bool
	socket         string
	credDir        string
	server         server.Config // what the allowed Origins follow from
}

// checkShellService warns if the service, which reads the settings when it starts, goes by another shell-when-locked. That
// it does not run (yet) is not looked at.
func checkShellService(sock string, whenLocked bool, log *slog.Logger) {
	c, err := shell.Dial(sock)
	if err != nil {
		return
	}
	defer c.Close()
	if r, err := c.Ask(shell.Request{Cmd: "status"}); err == nil && r.WhenLocked != whenLocked {
		log.Warn("y2-remote-shell.service still uses another value of shell-when-locked; restart it", "configured", whenLocked, "in_use", r.WhenLocked)
	}
}

func runShellService(c shellConfig, log *slog.Logger) int {
	if !c.on {
		log.Error("refusing to start: terminals are off (set shell = true in gateway.conf)")
		return conffile.ExitCode
	}
	sock, err := shell.SocketPath(c.socket)
	if err != nil {
		log.Error("refusing to start", "err", err)
		return conffile.ExitCode
	}
	plan, err := server.MakePlan(c.server)
	if err != nil { // the values themselves, as in the gateway
		log.Error("refusing to start", "err", err)
		return conffile.ExitCode
	}
	if c.credDir == "" {
		if c.credDir, err = auth.DefaultCredentialDir(); err != nil {
			log.Error("refusing to start", "err", err)
			return 1
		}
	}
	p := newReport(os.Stderr)
	desktop := shell.NewDesktop(func(open int) (string, string, string) {
		if open == 1 {
			return p.T("A terminal is open"), p.T("A device is using a terminal on this computer through y2-remote."), p.T("Disconnect")
		}
		return p.Tf("%d terminals are open", open), p.T("Devices are using terminals on this computer through y2-remote."), p.T("Disconnect")
	})
	s, err := shell.NewService(shell.Config{RPID: c.server.RPID, Origins: plan.Origins, CredDir: c.credDir, WhenLocked: c.whenLocked,
		Lock: desktop.Lock, Notify: desktop.Show, Starter: shell.NewHost(filepath.Join(filepath.Dir(sock), "terminal")), Log: log})
	if err != nil {
		log.Error("refusing to start", "err", err)
		return 1
	}
	desktop.Closed = func() { s.CloseAll(shell.EndHost) }
	l, err := ipc.ListenSameUser(sock)
	if err != nil {
		log.Error("cannot listen", "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log.Info("terminals can be opened", "socket", sock, "origins", plan.Origins, "when_locked", c.whenLocked)
	if err := s.Serve(ctx, l); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("stopped", "err", err)
		return 1
	}
	return 0
}
