// y2-remotectl reads and changes the settings of a running gateway (docs/SETTINGS.md).
// It talks to the gateway over the admin socket (it never writes the configuration file itself, except for recover).
//
// Usage:
//
//	y2-remotectl status [--json]
//	y2-remotectl config list [--json]
//	y2-remotectl config get <key> [--json]
//	y2-remotectl config set <key>=<value> ... [--yes] [--json]
//	y2-remotectl config unset <key> ... [--yes] [--json]
//	y2-remotectl config confirm
//	y2-remotectl config revert [--yes]
//	y2-remotectl recover [--config FILE]
//
// Human-readable output follows the environment's language (English or Japanese, see i18n.go);
// --json output is the same in every language.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/lang"
	"github.com/jyz002xyz/y2-remote/gateway/internal/settings"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// Exit codes
const (
	exitOK       = 0
	exitFail     = 1
	exitUsage    = 2
	exitNoGW     = 3
	exitDeclined = 4
)

const by = "y2-remotectl"

// timeFormat is the layout of times in human-readable output.
const timeFormat = "2006-01-02 15:04:05"

type cli struct {
	sock   string
	config string // the gateway's settings file, for recover ("": the user settings file)
	// shellSock is the socket of the service that opens terminals ("": the default; the same as the gateway's shell-socket)
	shellSock string
	json      bool
	yes       bool
	lang      string // message language: "en" or "ja"
	out       io.Writer
	errOut    io.Writer
	in        io.Reader
	isTTY     bool
	wait      time.Duration // how long to wait for a restart
	poll      time.Duration
	stateFn   func() (string, error)
}

func main() {
	defSock, _ := ipc.DefaultAdminSocketPath()
	c := &cli{sock: defSock, lang: lang.Env(), out: os.Stdout, errOut: os.Stderr, in: os.Stdin, isTTY: isTerminal(os.Stdin),
		wait: 30 * time.Second, poll: 250 * time.Millisecond, stateFn: settings.StateDir}
	os.Exit(c.run(os.Args[1:]))
}

func (c *cli) usage(w io.Writer) {
	fmt.Fprint(w, c.tr(`Usage:
  y2-remotectl status [--json]                        show the gateway status
  y2-remotectl config list [--json]                   list the settings
  y2-remotectl config get <key> [--json]              show one setting
  y2-remotectl config set <key>=<value> ... [--yes]   change settings (asks first when a restart is needed)
  y2-remotectl config unset <key> ... [--yes]         reset settings to their defaults
  y2-remotectl config confirm                         keep the pending change
  y2-remotectl config revert [--yes]                  undo the pending change
  y2-remotectl recover                                while the gateway is stopped, restore the configuration file from before the pending change
  y2-remotectl shell [status] [--json]                show whether terminals can be opened, and by which passkeys
  y2-remotectl shell allow <passkey>                  let a passkey open a terminal on this computer
  y2-remotectl shell deny <passkey>                   take that back
  y2-remotectl shell close                            disconnect all terminals
Common flags:
  --json            print JSON
  --yes             do not ask (required for changes that need a restart when not run from a terminal)
  --admin-socket P  admin socket (default $XDG_RUNTIME_DIR/y2-remote/admin.sock)
  --config FILE     recover only: the configuration file, if the gateway is started with -config
Exit codes: 0 success, 1 failure, 2 usage or invalid value, 3 cannot connect to the gateway, 4 declined at the prompt
`))
}

// run separates flags from positional arguments (flags may also follow positional arguments).
func (c *cli) run(args []string) int {
	fs := flag.NewFlagSet("y2-remotectl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	// The default is the c.sock that main chose (a temporary socket in tests); do not reset it to the default path here
	fs.StringVar(&c.sock, "admin-socket", c.sock, "")
	fs.StringVar(&c.config, "config", c.config, "")
	fs.StringVar(&c.shellSock, "shell-socket", c.shellSock, "")
	fs.BoolVar(&c.json, "json", c.json, "")
	fs.BoolVar(&c.yes, "yes", c.yes, "")
	help := fs.Bool("help", false, "")
	fs.BoolVar(help, "h", false, "")
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			fmt.Fprintln(c.errOut, "y2-remotectl:", err)
			c.usage(c.errOut)
			return exitUsage
		}
		args = fs.Args()
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	if *help {
		c.usage(c.out)
		return exitOK
	}
	if len(pos) == 0 {
		c.usage(c.errOut)
		return exitUsage
	}
	switch pos[0] {
	case "status":
		if len(pos) != 1 {
			break
		}
		return c.status()
	case "shell":
		if code, ok := c.shellCmd(pos[1:]); ok {
			return code
		}
	case "recover":
		if len(pos) != 1 {
			break
		}
		return c.recover()
	case "config":
		if len(pos) < 2 {
			break
		}
		rest := pos[2:]
		switch pos[1] {
		case "list":
			if len(rest) == 0 {
				return c.list("")
			}
		case "get":
			if len(rest) == 1 {
				return c.list(rest[0])
			}
		case "set":
			if len(rest) > 0 {
				var ch []admin.Change
				for _, kv := range rest {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						fmt.Fprintln(c.errOut, c.trf("Write changes as key=value: %q", kv))
						return exitUsage
					}
					ch = append(ch, admin.Change{Key: k, Value: v})
				}
				return c.set(ch)
			}
		case "unset":
			if len(rest) > 0 {
				var ch []admin.Change
				for _, k := range rest {
					ch = append(ch, admin.Change{Key: k, Reset: true})
				}
				return c.set(ch)
			}
		case "confirm":
			if len(rest) == 0 {
				return c.confirm()
			}
		case "revert":
			if len(rest) == 0 {
				return c.revert()
			}
		}
	}
	fmt.Fprintln(c.errOut, c.trf("y2-remotectl: invalid arguments: %s", strings.Join(pos, " ")))
	c.usage(c.errOut)
	return exitUsage
}

// call sends a request. When the gateway cannot be reached it says so and returns exitNoGW.
func (c *cli) call(req admin.Request) (admin.Response, int) {
	req.By = by
	resp, err := admin.Call(c.sock, req)
	if errors.Is(err, admin.ErrDenied) {
		fmt.Fprintln(c.errOut, c.tr("You may not manage the gateway. On Windows, run this from a terminal opened as administrator."))
		return resp, exitNoGW
	}
	if errors.Is(err, admin.ErrUnavailable) {
		fmt.Fprintln(c.errOut, c.tr("The gateway is not running (cannot connect to the admin socket)."))
		fmt.Fprintln(c.errOut, c.tr("To start it: systemctl --user start y2-remote-gateway.service"))
		return resp, exitNoGW
	}
	if err != nil && resp.Error == "" {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return resp, exitFail
	}
	return resp, exitOK
}

func (c *cli) printJSON(v any) {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func (c *cli) status() int {
	resp, code := c.call(admin.Request{Cmd: "status"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" || resp.Status == nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	if c.json {
		c.printJSON(resp.Status)
		return exitOK
	}
	st := resp.Status
	w := c.out
	fmt.Fprintln(w, c.trf("Gateway: running (PID %d, version %s, started %s)", st.PID, st.Version, st.Started.Local().Format(timeFormat)))
	for _, u := range st.URLs {
		fmt.Fprintf(w, "  URL: %s\n", u)
	}
	switch st.TailnetState {
	case "":
	case "open":
		fmt.Fprintln(w, c.tr("Tailscale: listening"))
	default:
		fmt.Fprintln(w, c.trf("Tailscale: not listening (%s)", st.TailnetState))
		fmt.Fprintln(w, c.tr("  What to do: y2-remote-gateway doctor"))
	}
	switch {
	case st.Network == "":
	case st.NetworkState == "open":
		fmt.Fprintln(w, c.trf("Allowed network %s: listening", st.Network))
	default:
		fmt.Fprintln(w, c.trf("Allowed network %s: not listening (%s)", st.Network, st.NetworkState))
		fmt.Fprintln(w, c.tr("  What to do: y2-remote-gateway doctor"))
	}
	fmt.Fprintln(w, c.trf("Connected clients: %d", st.Clients))
	if st.Sound {
		fmt.Fprintln(w, c.tr("Sound: a device is listening to the sound of this computer"))
	}
	if st.Helper {
		fmt.Fprintln(w, c.tr("Helper: connected"))
	} else {
		fmt.Fprintln(w, c.tr("Helper: not connected"))
	}
	if st.ConfigFile != "" {
		fmt.Fprintln(w, c.trf("Configuration file: %s", st.ConfigFile))
	} else {
		fmt.Fprintln(w, c.tr("Configuration file: none (-config none; settings cannot be changed)"))
	}
	if st.Trial != nil {
		c.printTrial(w, st.Trial)
	}
	if st.Last != nil {
		fmt.Fprintln(w, c.trf("Last change: %s (%s)", c.describeLast(st.Last), st.Last.At.Local().Format(timeFormat)))
	}
	return exitOK
}

func (c *cli) printTrial(w io.Writer, t *admin.Trial) {
	if t.RevertFailed && t.RemainingMS == 0 {
		fmt.Fprintln(w, c.tr("Pending: the previous settings could not be restored; trying again (check the free space and the settings file, or keep the new settings: y2-remotectl config confirm)"))
	} else if t.Phase == settings.PhaseTrial {
		fmt.Fprintln(w, c.trf("Pending: %d s left (keep: y2-remotectl config confirm, undo: y2-remotectl config revert)", (t.RemainingMS+999)/1000))
	} else {
		fmt.Fprintln(w, c.tr("Pending: starting with the new settings"))
	}
	for _, ch := range t.Changes {
		fmt.Fprintf(w, "  %s: %s → %s\n", ch.Key, c.show(ch.Old), c.show(ch.New))
	}
}

func (c *cli) describeLast(l *admin.Last) string {
	if l.Result == "confirmed" {
		return c.trf("kept (%s)", l.By)
	}
	if l.Result == settings.ResultEdited {
		return c.tr("not reverted, because the configuration file was edited after the change")
	}
	reason := map[string]string{
		settings.ReasonRequest:     c.tr("undone"),
		settings.ReasonTimeout:     c.tr("reverted because it was not confirmed in time"),
		settings.ReasonStartFailed: c.tr("reverted because the gateway could not start with the new settings"),
		settings.ReasonRecover:     c.tr("reverted by recover"),
		settings.ReasonUnfinished:  c.tr("reverted"),
	}[l.Reason]
	if reason == "" {
		reason = l.Reason
	}
	if l.Error != "" {
		reason += ": " + l.Error
	}
	return reason
}

func (c *cli) show(v string) string {
	if v == "" {
		return c.tr("(empty)")
	}
	return v
}

func (c *cli) sourceLabel(s string) string {
	switch s {
	case settings.SourceDefault:
		return c.tr("default")
	case settings.SourceSystem:
		return c.tr("system settings")
	case settings.SourceUser:
		return c.tr("user settings")
	case settings.SourceFile:
		return c.tr("configuration file")
	case settings.SourceCommandLine:
		return c.tr("command line")
	}
	return s
}

func (c *cli) list(key string) int {
	resp, code := c.call(admin.Request{Cmd: "config_get"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	items := resp.Items
	if key != "" {
		items = nil
		for _, it := range resp.Items {
			if it.Key == key {
				items = []admin.Item{it}
			}
		}
		if items == nil {
			fmt.Fprintln(c.errOut, c.trf("Unknown setting: %s", key))
			return exitUsage
		}
		if !c.json {
			it := items[0]
			fmt.Fprintln(c.out, it.Value)
			return exitOK
		}
		c.printJSON(items[0])
		return exitOK
	}
	if c.json {
		c.printJSON(items)
		return exitOK
	}
	kind := ""
	for _, it := range items {
		if it.Kind != kind {
			kind = it.Kind
			switch kind {
			case settings.KindServer:
				fmt.Fprintln(c.out, c.tr("# Server settings"))
			case settings.KindClient:
				fmt.Fprintln(c.out, c.tr("# Client defaults"))
			}
		}
		var notes []string
		notes = append(notes, c.sourceLabel(it.Source))
		if it.Restart {
			notes = append(notes, c.tr("restart"))
		}
		if it.Locked {
			notes = append(notes, c.tr("locked"))
		}
		fmt.Fprintf(c.out, "%-20s = %-32s (%s)\n", it.Key, c.show(it.Value), strings.Join(notes, ", "))
	}
	return exitOK
}

func (c *cli) printResult(r *admin.Result) {
	for _, e := range r.Errors {
		if e.Key != "" {
			fmt.Fprintf(c.errOut, "  %s: %s\n", e.Key, e.Message)
		} else {
			fmt.Fprintf(c.errOut, "  %s\n", e.Message)
		}
	}
}

// confirmPrompt returns true only when the answer is yes ("y", "yes", or the word for yes in the current language).
func (c *cli) confirmPrompt(msg string) (bool, int) {
	if c.yes {
		return true, exitOK
	}
	if !c.isTTY {
		fmt.Fprintln(c.errOut, c.tr("Cannot ask because this is not run from a terminal. Add --yes."))
		return false, exitUsage
	}
	fmt.Fprint(c.errOut, msg+" [y/N] ")
	line, _ := bufio.NewReader(c.in).ReadString('\n')
	switch a := strings.ToLower(strings.TrimSpace(line)); a {
	case "y", "yes":
		return true, exitOK
	default:
		if a != "" && a == strings.ToLower(c.tr("yes")) {
			return true, exitOK
		}
	}
	fmt.Fprintln(c.errOut, c.tr("Cancelled."))
	return false, exitDeclined
}

func (c *cli) set(changes []admin.Change) int {
	// Validate first (nothing is written)
	resp, code := c.call(admin.Request{Cmd: "config_validate", Changes: changes})
	if code != exitOK {
		return code
	}
	if resp.Result == nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	r := resp.Result
	if !r.OK {
		if c.json {
			c.printJSON(resp)
		} else {
			fmt.Fprintln(c.errOut, c.tr("Cannot change the settings:"))
			c.printResult(r)
		}
		return exitUsage
	}
	if !c.json {
		for _, ch := range r.Changes {
			fmt.Fprintf(c.out, "%s: %s → %s\n", ch.Key, c.show(ch.Old), c.show(ch.New))
		}
		for _, w := range r.Warnings {
			fmt.Fprintln(c.errOut, c.tr("Note:"), w)
		}
	}
	if r.Restart {
		st, code := c.call(admin.Request{Cmd: "status"})
		if code != exitOK {
			return code
		}
		n, trial := 0, 120
		if st.Status != nil {
			n, trial = st.Status.Clients, st.Status.TrialPeriod
		}
		msg := c.trf("This change restarts the gateway. Connected clients (%d) will be disconnected.\n"+
			"Unless you keep it within %d s after the restart (y2-remotectl config confirm, the settings app, or a client connected with the new settings), the previous settings are restored. Continue?", n, trial)
		if ok, code := c.confirmPrompt(msg); !ok {
			return code
		}
	}
	old := c.pid()
	resp, code = c.call(admin.Request{Cmd: "config_set", Changes: changes, RestartOK: r.Restart})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		if c.json {
			c.printJSON(resp)
		} else {
			fmt.Fprintln(c.errOut, c.tr("Cannot change the settings:"), resp.Error)
		}
		if resp.Code == "invalid" || resp.Code == "locked" {
			return exitUsage
		}
		return exitFail
	}
	if !resp.Result.Restart {
		if c.json {
			c.printJSON(resp.Result)
		} else {
			fmt.Fprintln(c.out, c.tr("Changed (takes effect for new connections)."))
		}
		return exitOK
	}
	return c.waitRestart(old)
}

func (c *cli) pid() int {
	resp, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by})
	if err != nil || resp.Status == nil {
		return 0
	}
	return resp.Status.PID
}

// waitRestart waits for the gateway to restart and reports whether it runs with the new settings (or reverted).
func (c *cli) waitRestart(oldPID int) int {
	if !c.json {
		fmt.Fprintln(c.out, c.tr("Restarting the gateway..."))
	}
	deadline := time.Now().Add(c.wait)
	time.Sleep(c.poll)
	for time.Now().Before(deadline) {
		resp, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by})
		if err == nil && resp.Status != nil {
			st := resp.Status
			switch {
			case st.Trial != nil && st.Trial.Phase == settings.PhaseTrial:
				if c.json {
					c.printJSON(st)
				} else {
					fmt.Fprintln(c.out, c.tr("Started with the new settings."))
					for _, u := range st.URLs {
						fmt.Fprintf(c.out, "  URL: %s\n", u)
					}
					c.printTrial(c.out, st.Trial)
				}
				return exitOK
			case st.Trial == nil && st.Last != nil && st.Last.Result == "reverted" && time.Since(st.Last.At) < c.wait+5*time.Second:
				if c.json {
					c.printJSON(st)
				} else {
					fmt.Fprintln(c.errOut, c.trf("The gateway could not start with the new settings; the previous settings were restored (%s).", c.describeLast(st.Last)))
				}
				return exitFail
			}
		}
		time.Sleep(c.poll)
	}
	fmt.Fprintln(c.errOut, c.tr("Could not confirm that the gateway restarted. Check with y2-remotectl status and journalctl --user -u y2-remote-gateway."))
	return exitFail
}

func (c *cli) confirm() int {
	resp, code := c.call(admin.Request{Cmd: "config_confirm"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, resp.Error)
		return exitFail
	}
	fmt.Fprintln(c.out, c.tr("Kept the settings change."))
	return exitOK
}

func (c *cli) revert() int {
	st, code := c.call(admin.Request{Cmd: "status"})
	if code != exitOK {
		return code
	}
	if st.Status == nil || st.Status.Trial == nil {
		fmt.Fprintln(c.errOut, c.tr("There is no pending change."))
		return exitFail
	}
	if ok, code := c.confirmPrompt(c.trf("This restores the previous settings and restarts the gateway. Connected clients (%d) will be disconnected. Continue?", st.Status.Clients)); !ok {
		return code
	}
	resp, code := c.call(admin.Request{Cmd: "config_revert"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, resp.Error)
		return exitFail
	}
	fmt.Fprintln(c.out, c.tr("Restoring the previous settings and restarting the gateway."))
	return exitOK
}

// notListening reports whether err from admin.Call means that nothing listens on the admin socket. Any other failure
// (no answer in time, a peer of another user, a refused request) may come from a gateway that is running.
func notListening(err error) bool {
	return errors.Is(err, admin.ErrUnavailable) && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED))
}

// recoverFile returns the settings file recover may restore: --config, or the user settings file.
func (c *cli) recoverFile() (string, error) {
	if c.config != "" {
		return filepath.Abs(c.config)
	}
	paths := conffile.Paths("gateway")
	if len(paths) < 2 {
		return "", errors.New("cannot find the user settings file")
	}
	return paths[1], nil
}

func (c *cli) recover() int {
	_, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by})
	if err == nil {
		fmt.Fprintln(c.errOut, c.tr("The gateway is running. Use y2-remotectl config revert instead."))
		return exitFail
	}
	if !notListening(err) {
		fmt.Fprintln(c.errOut, c.tr("Cannot tell whether the gateway has stopped. Stop it first:"), err)
		return exitFail
	}
	file, err := c.recoverFile()
	if err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	dir, err := c.stateFn()
	if err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	p, err := settings.Recover(dir, file, time.Now())
	if errors.Is(err, settings.ErrInUse) {
		fmt.Fprintln(c.errOut, c.tr("The gateway is running. Use y2-remotectl config revert instead."))
		return exitFail
	}
	if errors.Is(err, settings.ErrOtherFile) {
		fmt.Fprintln(c.errOut, c.tr("Cannot restore:"), err)
		fmt.Fprintln(c.errOut, c.tr("If the gateway is started with -config, give the same file with --config."))
		return exitFail
	}
	if errors.Is(err, settings.ErrEdited) {
		fmt.Fprintln(c.errOut, c.trf("The configuration file %s was edited after the change, so it was left as it is. The change is no longer pending.", file))
		return exitFail
	}
	if err != nil {
		fmt.Fprintln(c.errOut, c.tr("Cannot restore:"), err)
		return exitFail
	}
	if p == nil {
		fmt.Fprintln(c.out, c.tr("There is no pending change."))
		return exitOK
	}
	fmt.Fprintln(c.out, c.trf("Restored the configuration file %s to its content before the change.", p.File))
	for _, ch := range p.Changes {
		fmt.Fprintln(c.out, c.trf("  %s: %s (undone value %s)", ch.Key, c.show(ch.Old), c.show(ch.New)))
	}
	fmt.Fprintln(c.out, c.tr("To start it: systemctl --user start y2-remote-gateway.service"))
	return exitOK
}
