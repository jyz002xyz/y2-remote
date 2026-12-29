package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/grants"
	"github.com/jyz002xyz/y2-remote/gateway/internal/shell"
)

// shellCmd handles "y2-remotectl shell ..." (docs/TERMINAL.md). It talks to the service that opens terminals, not to
// the gateway, and writes the grants of the passkeys itself.
func (c *cli) shellCmd(pos []string) (code int, ok bool) {
	switch {
	case len(pos) == 0, len(pos) == 1 && pos[0] == "status":
		return c.shellStatus(), true
	case len(pos) == 1 && pos[0] == "close":
		if _, code := c.shellCall("close"); code != exitOK {
			return code, true
		}
		fmt.Fprintln(c.out, c.tr("All terminals are disconnected. Programs in a terminal that is kept go on (to end them: systemctl --user stop y2-remote-terminal.service)."))
		return exitOK, true
	case len(pos) == 2 && (pos[0] == "allow" || pos[0] == "deny"):
		return c.shellGrant(pos[1], pos[0] == "allow"), true
	}
	return 0, false
}

func (c *cli) shellCall(cmd string) (shell.Reply, int) {
	p, err := shell.SocketPath(c.shellSock)
	if err == nil {
		var r shell.Reply
		if r, err = shell.Call(p, shell.Request{Cmd: cmd}); err == nil && r.Error == "" {
			return r, exitOK
		} else if err == nil {
			fmt.Fprintln(c.errOut, "y2-remotectl:", r.Error)
			return r, exitFail
		}
	}
	fmt.Fprintln(c.errOut, c.tr("Terminals are off: the service that opens them is not running."))
	fmt.Fprintln(c.errOut, c.tr("To use them, set shell = true in gateway.conf, restart the gateway, and run: systemctl --user enable --now y2-remote-shell.service"))
	return shell.Reply{}, exitNoGW
}

// shellPasskey is a passkey in the output of "shell status --json".
type shellPasskey struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Allowed bool   `json:"allowed"`

	key     []byte
	created time.Time
}

func (c *cli) shellPasskeys(r shell.Reply) ([]shellPasskey, grants.File, error) {
	st, err := auth.ReadStore(r.CredDir, r.RPID)
	if err != nil {
		return nil, grants.File{}, err
	}
	g, err := grants.Load(r.CredDir, r.RPID)
	if err != nil {
		return nil, g, err
	}
	out, keys := []shellPasskey{}, map[string][]byte{}
	for _, rec := range st.Records {
		id, k := rec.ID(), rec.Credential.PublicKey
		out = append(out, shellPasskey{id, rec.Label, g.Has(id, k, grants.Shell), k, rec.CreatedAt})
		keys[id] = k
	}
	g.Keep(keys)
	return out, g, nil
}

func (c *cli) shellStatus() int {
	r, code := c.shellCall("status")
	if code != exitOK {
		return code
	}
	ks, _, err := c.shellPasskeys(r)
	if err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	if c.json {
		c.printJSON(map[string]any{"open": r.Open, "keeps": r.Keeps, "when_locked": r.WhenLocked, "passkeys": ks})
		return exitOK
	}
	fmt.Fprintln(c.out, c.trf("Terminals open now: %d", r.Open))
	if r.WhenLocked {
		fmt.Fprintln(c.out, c.tr("While the desktop is locked: allowed"))
	} else {
		fmt.Fprintln(c.out, c.tr("While the desktop is locked: refused"))
	}
	if !r.Keeps {
		fmt.Fprintln(c.out, c.tr("tmux is not installed: a terminal ends when the device disconnects."))
	}
	fmt.Fprintln(c.out, c.tr("Passkeys:"))
	for _, k := range ks {
		s := c.tr("not allowed")
		if k.Allowed {
			s = c.tr("allowed")
		}
		fmt.Fprintf(c.out, "  %.12s  %s  %q\n", k.ID, s, k.Label)
	}
	return exitOK
}

// shellGrant allows or denies terminals to the passkey with the given name, or whose ID starts with it.
func (c *cli) shellGrant(name string, on bool) int {
	r, code := c.shellCall("status")
	if code != exitOK {
		return code
	}
	ks, g, err := c.shellPasskeys(r)
	if err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	var found []shellPasskey
	for _, k := range ks {
		if k.Label == name || len(name) >= 6 && strings.HasPrefix(k.ID, name) {
			found = append(found, k)
		}
	}
	switch len(found) {
	case 0:
		fmt.Fprintln(c.errOut, c.trf("No passkey is called %q (see: y2-remotectl shell status).", name))
		return exitFail
	case 1:
	default:
		fmt.Fprintln(c.errOut, c.trf("More than one passkey is called %q. Give the beginning of its ID instead (see: y2-remotectl shell status).", name))
		return exitFail
	}
	k := found[0]
	if err := g.Set(r.CredDir, k.ID, k.key, grants.Shell, on); err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	if on {
		// Names can be changed on the admin page, from another device
		fmt.Fprintln(c.out, c.trf("Passkey %.12s, enrolled on %s", k.ID, k.created.Local().Format("2006-01-02 15:04")))
		fmt.Fprintln(c.out, c.trf("The passkey %q may now open a terminal. Whoever uses it can do on this computer everything that you can.", k.Label))
	} else {
		fmt.Fprintln(c.out, c.trf("The passkey %q may not open terminals any more. One that it has open is disconnected.", k.Label))
	}
	return exitOK
}
