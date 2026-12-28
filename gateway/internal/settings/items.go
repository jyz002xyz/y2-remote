// Package settings reads and writes the gateway's settings while it keeps running (docs/SETTINGS.md).
// Value validation, writing the settings file, audit logging, applying changes (immediately or by restarting) and
// reverting when a change is not confirmed are all gathered here.
// The CLI (y2-remotectl) and the GUI (y2-remote-settings) use this through the admin socket (gateway/internal/admin).
package settings

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Item kinds
const (
	KindServer = "server" // server settings
	KindClient = "client" // client defaults
)

// Limits on item ranges
const (
	MinPort        = 1024
	MaxIdleTimeout = 24 * time.Hour
	MaxAllowHosts  = 16
	MaxRPName      = 64
)

// item defines one setting.
type item struct {
	key     string
	label   string // short English display name (the CLI and GUI translate by key)
	kind    string
	typ     string // addr, ip, port, dns, string, list, path, duration, bool, enum, kinds, size, rate, int
	restart bool   // changing it requires a restart
	secret  bool   // keep the value out of the audit log (no such item at the moment)
	choices []string
	min     string
	max     string
	// norm checks one value and returns it normalized (called per element for list items)
	norm func(v string) (string, error)
}

func (it *item) list() bool { return it.typ == "list" }

// items are the settings readable and writable through the admin socket (in display order).
var items = []*item{
	{key: "listen", label: "Listen address (IP:port)", kind: KindServer, typ: "addr", restart: true, min: strconv.Itoa(MinPort), max: "65535", norm: normListen},
	{key: "ice-ip", label: "ICE IP address", kind: KindServer, typ: "ip", restart: true, norm: normICEIP},
	{key: "ice-port", label: "ICE port", kind: KindServer, typ: "port", restart: true, min: strconv.Itoa(MinPort), max: "65535", norm: normPort},
	{key: "rp-id", label: "RP ID", kind: KindServer, typ: "dns", restart: true, norm: normRPID},
	{key: "rp-name", label: "RP display name", kind: KindServer, typ: "string", restart: true, max: strconv.Itoa(MaxRPName), norm: normRPName},
	{key: "allow-host", label: "Allowed hosts", kind: KindServer, typ: "list", restart: true, max: strconv.Itoa(MaxAllowHosts), norm: normAllowHost},
	{key: "tls-cert", label: "TLS certificate", kind: KindServer, typ: "path", restart: true, norm: normPath},
	{key: "tls-key", label: "TLS private key", kind: KindServer, typ: "path", restart: true, norm: normPath},
	{key: "idle-timeout", label: "Idle timeout", kind: KindServer, typ: "duration", min: "0", max: MaxIdleTimeout.String(), norm: normIdleTimeout},
	{key: "idle-warn", label: "Idle warning", kind: KindServer, typ: "duration", max: MaxIdleTimeout.String(), norm: normIdleWarn},
	{key: "host-layout", label: "Host keyboard layout", kind: KindServer, typ: "enum", choices: []string{"us", "jp"}, norm: enum("us", "jp")},
	// Clipboard sharing (docs/CLIPBOARD.md section 3; clip.go)
	{key: "clipboard-to-host", label: "Clipboard: device to host", kind: KindServer, typ: "kinds", choices: []string{"text", "image", "file"}, norm: normKinds},
	{key: "clipboard-to-client", label: "Clipboard: host to device", kind: KindServer, typ: "kinds", choices: []string{"text", "image", "file"}, norm: normKinds},
	{key: "clipboard-max-text", label: "Clipboard: largest text", kind: KindServer, typ: "size", min: FormatSize(MinClipText), max: FormatSize(ipc.MaxClipText), norm: normSize(MinClipText, ipc.MaxClipText)},
	{key: "clipboard-max-image", label: "Clipboard: largest image", kind: KindServer, typ: "size", min: FormatSize(MinClipImage), max: FormatSize(ipc.MaxClipImage), norm: normSize(MinClipImage, ipc.MaxClipImage)},
	{key: "clipboard-max-file", label: "Clipboard: largest file", kind: KindServer, typ: "size", min: FormatSize(MinClipFile), max: FormatSize(ipc.MaxClipFile), norm: normSize(MinClipFile, ipc.MaxClipFile)},
	{key: "clipboard-max-files", label: "Clipboard: files per transfer", kind: KindServer, typ: "int", min: "1", max: strconv.Itoa(ipc.MaxClipItems), norm: normInt(1, ipc.MaxClipItems)},
	{key: "clipboard-max-total", label: "Clipboard: total per transfer", kind: KindServer, typ: "size", min: FormatSize(MinClipTotal), max: FormatSize(ipc.MaxClipTotal), norm: normSize(MinClipTotal, ipc.MaxClipTotal)},
	{key: "clipboard-rate", label: "Clipboard: transfer rate", kind: KindServer, typ: "rate", min: FormatRate(ipc.MinClipRate), max: FormatRate(ipc.MaxClipRate), norm: normRate},
	{key: "client-low-latency", label: "Low-latency playback", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-cursor-local", label: "Draw the host cursor locally", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-hud-details", label: "Keep HUD details open", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-text-method", label: "Committed text input method", kind: KindClient, typ: "enum", choices: []string{"ibus", "clipboard"}, norm: enum("ibus", "clipboard")},
	{key: "client-language", label: "Language of the browser client", kind: KindClient, typ: "enum", choices: []string{"auto", "en", "ja"}, norm: enum("auto", "en", "ja")},
}

var itemByKey = func() map[string]*item {
	m := map[string]*item{}
	for _, it := range items {
		m[it.key] = it
	}
	return m
}()

// Keys returns the names of the managed settings in display order.
func Keys() []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.key
	}
	return out
}

// unmanaged lists flags that cannot be changed through the admin socket (so the reason can be reported).
var unmanaged = map[string]bool{"web": true, "socket": true, "admin-socket": true, "cred-dir": true, "audit-log": true, "debug": true,
	"config": true, "settings-trial": true, "allow-network": true, "also-listen": true, "helper-trust": true, "sound": true,
	"shell": true, "shell-when-locked": true, "shell-socket": true}

// normalize normalizes a value read from a file as far as possible (unchanged if it cannot be parsed; for comparison
// and display).
func (it *item) normalize(v string) string {
	if n, err := it.norm(v); err == nil {
		return n
	}
	return v
}

func splitHostPort(v string) (string, int, error) {
	host, ps, err := net.SplitHostPort(v)
	if err != nil {
		return "", 0, fmt.Errorf("write it as IP:port (%v)", err)
	}
	p, err := strconv.Atoi(ps)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, fmt.Errorf("invalid port number %q", ps)
	}
	return host, p, nil
}

// errNetworkFile: which networks the gateway listens on is decided in the settings file or on the command line only.
var errNetworkFile = errors.New("network can only be set in the settings file or with a flag")

func normListen(v string) (string, error) {
	host, port, err := splitHostPort(v)
	if err != nil {
		return "", err
	}
	if host == server.NetworkHost {
		return "", errNetworkFile
	}
	if host == "tailscale" {
		return net.JoinHostPort(host, strconv.Itoa(port)), nil
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return "", fmt.Errorf("write an IP address or tailscale (%q)", host)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

func normICEIP(v string) (string, error) {
	if v == "" || v == "tailscale" {
		return v, nil
	}
	if v == server.NetworkHost {
		return "", errNetworkFile
	}
	ip, err := server.ValidateICEIP(v)
	if err != nil {
		return "", err
	}
	return ip.String(), nil
}

func normPort(v string) (string, error) {
	p, err := strconv.Atoi(v)
	if err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("port must be an integer from 1 to 65535 (%q)", v)
	}
	return strconv.Itoa(p), nil
}

func normRPID(v string) (string, error) {
	v = strings.TrimSuffix(v, ".")
	if v == "" || len(v) > 253 || v != strings.ToLower(v) || strings.ContainsAny(v, ":/ ") {
		return "", fmt.Errorf("RP ID must be a lowercase DNS name (%q)", v)
	}
	return v, nil
}

func normRPName(v string) (string, error) {
	if v == "" || utf8.RuneCountInString(v) > MaxRPName || !utf8.ValidString(v) {
		return "", fmt.Errorf("RP display name must be 1 to %d characters", MaxRPName)
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", errors.New("RP display name must not contain control characters")
		}
		if auth.Invisible(r) {
			return "", errors.New("RP display name must not contain invisible characters")
		}
	}
	return v, nil
}

func normAllowHost(v string) (string, error) {
	if err := server.ValidateAllowHost(v); err != nil {
		return "", err
	}
	return v, nil
}

func normPath(v string) (string, error) {
	if !filepath.IsAbs(v) || strings.ContainsAny(v, "\x00\n\r") {
		return "", fmt.Errorf("write an absolute path (%q)", v)
	}
	return filepath.Clean(v), nil
}

func normIdleTimeout(v string) (string, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return "", fmt.Errorf("invalid duration (e.g. 30m, 90s): %q", v)
	}
	if d != 0 && (d < server.MinIdleTimeout || d > MaxIdleTimeout) {
		return "", fmt.Errorf("idle timeout must be 0 (never disconnect) or from %v to %v (%v)", server.MinIdleTimeout, MaxIdleTimeout, d)
	}
	return d.String(), nil
}

func normIdleWarn(v string) (string, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return "", fmt.Errorf("invalid duration (e.g. 1m, 30s): %q", v)
	}
	if d <= 0 || d > MaxIdleTimeout {
		return "", fmt.Errorf("idle warning must be longer than 0 and at most %v (%v)", MaxIdleTimeout, d)
	}
	return d.String(), nil
}

func normBool(v string) (string, error) {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return "", fmt.Errorf("must be true or false (%q)", v)
	}
	return strconv.FormatBool(b), nil
}

func enum(choices ...string) func(string) (string, error) {
	return func(v string) (string, error) {
		for _, c := range choices {
			if v == c {
				return v, nil
			}
		}
		return "", fmt.Errorf("must be one of %s (%q)", strings.Join(choices, ", "), v)
	}
}

// ValidateValue checks the value of one setting (used at startup).
func ValidateValue(key, v string) error {
	it := itemByKey[key]
	if it == nil {
		return fmt.Errorf("unknown setting %q", key)
	}
	_, err := it.norm(v)
	return err
}
