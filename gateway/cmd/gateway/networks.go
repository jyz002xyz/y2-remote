package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lannet"
)

// runNetworks lists the networks this computer is connected to, with the line that allows each of them.
func runNetworks(args []string) int {
	fs := flag.NewFlagSet("networks", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: y2-remote-gateway networks [--json]")
		fmt.Fprintln(fs.Output(), "Lists the networks this computer is connected to now, with the allow-network line for each. Changes no settings; it asks the routers whether they are there.")
	}
	asJSON := fs.Bool("json", false, "print the list for programs")
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	r := newReport(os.Stdout)
	cs, managed, err := lannet.List()
	if err != nil {
		fmt.Fprintln(os.Stderr, r.Tf("The networks cannot be listed: %v", err))
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(r.w).Encode(map[string]any{"networks": r.list(cs)})
		return 0
	}
	r.networks(cs, managed)
	return 0
}

// listed is one network of networks --json. Problem is in the user's language.
type listed struct {
	Kind      string `json:"kind"` // wifi, wired, vpn
	Name      string `json:"name,omitempty"`
	Interface string `json:"interface"`
	Address   string `json:"address"`
	Line      string `json:"line,omitempty"` // the value for allow-network
	Problem   string `json:"problem,omitempty"`
}

func (r *report) list(cs []lannet.Candidate) []listed {
	out := []listed{}
	for _, c := range cs {
		l := listed{Kind: "wired", Interface: strings.Trim(printable(c.Interface), "\""), Address: c.Address.String()}
		switch c.Kind {
		case lannet.KindWifi:
			l.Kind = "wifi"
		case lannet.KindVPN:
			l.Kind = "vpn"
		}
		if c.Name != "" {
			l.Name = printable(c.Name)
		}
		if c.Problem != "" {
			l.Problem = r.why(c.Problem)
		} else {
			l.Line = c.Line
		}
		out = append(out, l)
	}
	return out
}

func (r *report) networks(cs []lannet.Candidate, managed bool) {
	pr := func(s string) { fmt.Fprintln(r.w, s) }
	if len(cs) > 0 {
		r.private()
	}
	if !managed {
		pr(r.T("NetworkManager does not answer: Wi-Fi networks cannot be allowed."))
		pr("")
	}
	usable, wifi, wired := false, false, false
	for _, c := range cs {
		kind := r.T("Wired")
		switch c.Kind {
		case lannet.KindWifi:
			kind = r.T("Wi-Fi")
		case lannet.KindVPN:
			kind = r.T("VPN")
		}
		name := ""
		if c.Name != "" {
			name = " " + printable(c.Name)
		}
		pr(r.Tf("%s%s (%s, this computer is %s)", kind, name, c.Interface, c.Address))
		if c.Problem != "" {
			pr("  " + r.Tf("Cannot be used now: %s", r.why(c.Problem)))
		} else {
			usable = true
			wifi = wifi || c.Kind == lannet.KindWifi
			wired = wired || c.Kind == lannet.KindWired
			pr("  allow-network = " + c.Line)
		}
		pr("")
	}
	if len(cs) == 0 {
		pr(r.T("This computer is not connected to a network that could be allowed."))
	}
	if !usable {
		return
	}
	pr(r.T("Allow a network only if you trust everyone who uses it: all its devices can reach the login page."))
	pr(r.T("Put its line into gateway.conf, together with listen = network:8443. Only one network can be allowed."))
	if wifi {
		pr(r.T("Wi-Fi: someone who knows the password can set up a network that looks the same. Do not allow a network whose password was given to guests or is shown in a shop."))
	}
	if wired {
		pr(r.T("Wired: router: keeps the gateway from listening on another network by accident. It does not stop someone who imitates your router. After replacing the router, run this command again."))
	}
}

// private reminds that the output describes the user's own network: people paste it into public bug reports.
func (r *report) private() {
	fmt.Fprintln(r.w, r.T("Before you show this output to others (in a bug report, for example), replace the names, the addresses, and what follows nm: and router: in it. They describe your network; the address of a router can even tell where it is."))
	fmt.Fprintln(r.w)
}

// printable quotes names that contain anything but letters, digits, spaces and plain signs: the name of a Wi-Fi
// network is chosen by whoever set it up.
func printable(s string) string {
	if strings.ContainsFunc(s, func(c rune) bool { return !unicode.IsPrint(c) }) {
		return fmt.Sprintf("%+q", s)
	}
	return "\"" + s + "\""
}
