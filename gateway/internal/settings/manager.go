package settings

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// Default and range of the confirmation period (-settings-trial)
const (
	DefaultTrial = 2 * time.Minute
	MinTrial     = 3 * time.Second
	MaxTrial     = 30 * time.Minute
)

// Layer names (where a value comes from; later layers override earlier ones)
const (
	SourceDefault     = "default"
	SourceSystem      = "system"       // /etc/y2-remote/gateway.conf
	SourceUser        = "user"         // ~/.config/y2-remote/gateway.conf
	SourceFile        = "file"         // file given with -config
	SourceCommandLine = "command-line" // command-line flags
)

// Layer is one layer of values (a settings file or the command line).
type Layer struct {
	Source string
	Path   string
	Values map[string][]string
}

// Live holds the settings applied without a restart (passed to server.Server.ApplyLive).
type Live = server.Live

// Applier applies the live settings (server.Server).
type Applier interface {
	ApplyLive(Live)
}

// Info reports the gateway's current state (status; server.Server).
type Info interface {
	Info() server.Info
}

// Prober checks whether a port is free (replaced in tests).
type Prober interface {
	TCP(addr string) error
	UDP(addr string) error
}

// Options describes how to build a Manager.
type Options struct {
	Defaults  map[string]string // default value of each setting (the flag defaults)
	Layers    []Layer           // in the order read (system, user, file, command-line)
	WritePath string            // settings file that changes are written to (changes are refused if empty)
	StateDir  string            // where the pending state is kept
	Trial     time.Duration     // confirmation period
	Version   string

	Now              func() time.Time
	Audit            func(event string, fields map[string]any)
	Prober           Prober
	AllowNetwork     []string // allow-network, for the checks across settings (it cannot be changed here)
	AlsoListen       string   // also-listen, likewise
	HelperTrust      string   // helper-trust, likewise
	ResolveTailscale func(v string, withPort bool) (string, error)
	LoadCert         func(cert, key string) error
	Restart          func() // requests a restart (gateway main)
	Log              *slog.Logger
}

// Manager reads and writes settings and holds the pending-confirmation state.
type Manager struct {
	opt Options

	mu      sync.Mutex
	applier Applier
	info    Info
	pending *Pending // change awaiting confirmation (nil if none)
	timer   *time.Timer
	started time.Time
	// restarting is set once a restart has been requested (other changes are refused)
	restarting bool
	// revertFailed is set while the pending change could not be reverted (shown to the owner; tried again later)
	revertFailed bool
	// edited is set when the pending change was dropped because the settings file was edited: this process goes on with
	// settings that nobody confirmed, and that are not those in the file
	edited bool
	// tried is the content of the settings file with the pending change, kept when the previous content was written back
	// but the revert could not be completed: Confirm needs it (nil otherwise)
	tried []byte
	// back is set when this process started with the previous settings, but the pending state could not be removed: there
	// is nothing left to confirm
	back bool
}

// New creates a Manager.
func New(opt Options) *Manager {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Audit == nil {
		opt.Audit = func(string, map[string]any) {}
	}
	if opt.Prober == nil {
		opt.Prober = netProber{}
	}
	if opt.Log == nil {
		opt.Log = slog.New(slog.DiscardHandler)
	}
	if opt.Trial == 0 {
		opt.Trial = DefaultTrial
	}
	return &Manager{opt: opt, started: opt.Now()}
}

// ValidateTrial checks the value of -settings-trial.
func ValidateTrial(d time.Duration) error {
	if d < MinTrial || d > MaxTrial {
		return fmt.Errorf("confirmation period must be from %v to %v (given: %v)", MinTrial, MaxTrial, d)
	}
	return nil
}

// Attach connects the started server (for applying live settings and reading its state).
func (m *Manager) Attach(a Applier, i Info) {
	m.mu.Lock()
	m.applier, m.info = a, i
	m.mu.Unlock()
	if a != nil {
		a.ApplyLive(m.Live())
	}
}

// ---- Values ----

func (m *Manager) writableLayer() int {
	for i, l := range m.opt.Layers {
		if l.Path != "" && l.Path == m.opt.WritePath {
			return i
		}
	}
	return -1
}

// effective returns the current value with all layers applied (list items add up every layer, like repeating a flag).
func effective(it *item, defaults map[string]string, layers []Layer) (vals []string, source string) {
	source = SourceDefault
	if it.list() {
		for _, l := range layers {
			if v, ok := l.Values[it.key]; ok {
				for _, x := range v {
					vals = append(vals, it.normalize(x))
				}
				source = l.Source
			}
		}
		if source == SourceDefault && defaults[it.key] != "" {
			vals = []string{defaults[it.key]}
		}
		return vals, source
	}
	vals = []string{it.normalize(defaults[it.key])}
	for _, l := range layers {
		if v, ok := l.Values[it.key]; ok && len(v) > 0 {
			vals = []string{it.normalize(v[len(v)-1])}
			source = l.Source
		}
	}
	return vals, source
}

func (m *Manager) value(key string) []string {
	v, _ := effective(itemByKey[key], m.opt.Defaults, m.opt.Layers)
	return v
}

func (m *Manager) scalar(key string) string {
	v := m.value(key)
	if len(v) == 0 {
		return ""
	}
	return v[0]
}

func (m *Manager) locked(key string) bool {
	for _, l := range m.opt.Layers {
		if l.Source == SourceCommandLine {
			if _, ok := l.Values[key]; ok {
				return true
			}
		}
	}
	return false
}

// present reports whether the setting is written in any layer (other than the defaults).
func present(key string, layers []Layer) bool {
	for _, l := range layers {
		if _, ok := l.Values[key]; ok {
			return true
		}
	}
	return false
}

// Items returns the current values of all settings (config_get).
func (m *Manager) Items() []admin.Item {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]admin.Item, 0, len(items))
	for _, it := range items {
		v, src := effective(it, m.opt.Defaults, m.opt.Layers)
		out = append(out, admin.Item{
			Key: it.key, Kind: it.kind, Type: it.typ, Value: strings.Join(v, ","), Default: it.normalize(m.opt.Defaults[it.key]),
			Source: src, Restart: it.restart, Locked: m.locked(it.key), Choices: it.choices, Min: it.min, Max: it.max, Label: it.label,
		})
	}
	return out
}

// Live returns the current values of the live settings.
func (m *Manager) Live() Live {
	l := liveFrom(m.scalar)
	// Whether host-layout is configured (a settings file or the command line); if not, the gateway uses the layout the
	// helper found on the host
	_, src := effective(itemByKey["host-layout"], m.opt.Defaults, m.opt.Layers)
	l.HostLayoutSet = src != SourceDefault
	return l
}

func liveFrom(get func(string) string) Live {
	t, _ := time.ParseDuration(get("idle-timeout"))
	w, _ := time.ParseDuration(get("idle-warn"))
	t, w, _ = server.EffectiveIdle(t, w)
	b := func(k string) bool { v, _ := strconv.ParseBool(get(k)); return v }
	clip, err := ClipPolicyFrom(get)
	if err != nil {
		// Not reached with values checked at startup and by Set; if it were, share nothing rather than guess
		clip = server.DefaultClipPolicy
		clip.ToHost, clip.ToClient = []string{}, []string{}
	}
	return Live{
		IdleTimeout: t, IdleWarn: w, HostLayout: get("host-layout"), Clip: clip,
		Client: server.ClientDefaults{
			LowLatency: b("client-low-latency"), CursorLocal: b("client-cursor-local"), HUDDetails: b("client-hud-details"),
			TextMethod: get("client-text-method"), Language: get("client-language"),
		},
	}
}

// ---- Validation ----

// plan holds the validation result and what is needed to write it.
type plan struct {
	res     admin.Result
	write   map[string][]string // new lines per key in the layer being written (nil deletes the lines)
	order   []string
	layers  []Layer // layers after the change
	restart bool
}

func fieldErr(key, format string, a ...any) admin.FieldError {
	return admin.FieldError{Key: key, Message: fmt.Sprintf(format, a...)}
}

// msgLocked is the error for a setting given on the command line. Set uses it to choose the "locked" code.
const msgLocked = "set by a command-line flag, so changing it would have no effect"

// Validate checks changes (without writing).
func (m *Manager) Validate(changes []admin.Change) admin.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.validateLocked(changes).res
}

func (m *Manager) validateLocked(changes []admin.Change) *plan {
	p := &plan{write: map[string][]string{}}
	bad := func(e admin.FieldError) { p.res.Errors = append(p.res.Errors, e) }
	if len(changes) == 0 {
		bad(fieldErr("", "no settings to change"))
		return p
	}
	wl := m.writableLayer()
	if m.opt.WritePath == "" || wl < 0 {
		bad(fieldErr("", "the gateway was started without a settings file (-config none), so settings cannot be changed"))
		return p
	}
	// Build the layers after the change (only the layer being written is replaced)
	p.layers = make([]Layer, len(m.opt.Layers))
	copy(p.layers, m.opt.Layers)
	nl := Layer{Source: m.opt.Layers[wl].Source, Path: m.opt.Layers[wl].Path, Values: map[string][]string{}}
	for k, v := range m.opt.Layers[wl].Values {
		nl.Values[k] = v
	}
	seen := map[string]bool{}
	for _, c := range changes {
		it := itemByKey[c.Key]
		switch {
		case it == nil && unmanaged[c.Key]:
			bad(fieldErr(c.Key, "%s cannot be changed through the admin socket (change it in the settings file or with a flag)", c.Key))
			continue
		case it == nil:
			bad(fieldErr(c.Key, "unknown setting"))
			continue
		case seen[c.Key]:
			bad(fieldErr(c.Key, "the same setting appears twice"))
			continue
		case m.locked(c.Key):
			bad(fieldErr(c.Key, msgLocked))
			continue
		}
		seen[c.Key] = true
		p.order = append(p.order, c.Key)
		if c.Reset {
			delete(nl.Values, c.Key)
			p.write[c.Key] = nil
			continue
		}
		v := strings.TrimSpace(c.Value)
		var vals []string
		if it.list() {
			for _, x := range strings.Split(v, ",") {
				if x = strings.TrimSpace(x); x == "" {
					continue
				}
				n, err := it.norm(x)
				if err != nil {
					bad(fieldErr(c.Key, "%v", err))
					continue
				}
				if slices.Contains(vals, n) {
					bad(fieldErr(c.Key, "%s is listed more than once", n))
					continue
				}
				vals = append(vals, n)
			}
		} else {
			n, err := it.norm(v)
			if err != nil {
				bad(fieldErr(c.Key, "%v", err))
				continue
			}
			vals = []string{n}
		}
		nl.Values[c.Key] = vals
		p.write[c.Key] = vals
	}
	if len(p.res.Errors) > 0 {
		return p
	}
	p.layers[wl] = nl

	// Values before and after the change
	get := func(layers []Layer) func(string) []string {
		return func(k string) []string { v, _ := effective(itemByKey[k], m.opt.Defaults, layers); return v }
	}
	oldV, newV := get(m.opt.Layers), get(p.layers)
	changed := map[string]bool{}
	for _, k := range p.order {
		o, n := strings.Join(oldV(k), ","), strings.Join(newV(k), ",")
		if o == n {
			// Same as the current value (only the file's line changes). It is written but not counted as a change
			continue
		}
		it := itemByKey[k]
		if it.secret {
			o, n = "(omitted: secret)", "(omitted: secret)"
		}
		p.res.Changes = append(p.res.Changes, admin.ValueChange{Key: k, Old: o, New: n})
		if o != n {
			changed[k] = true
			if it.restart {
				p.restart = true
			}
		}
		if it.list() && present(k, m.opt.Layers[:wl]) {
			p.res.Warnings = append(p.res.Warnings, fmt.Sprintf("%s is also set in the system settings, so those values remain", k))
		}
	}
	if len(p.res.Changes) == 0 {
		bad(fieldErr("", "the values are the same as now"))
		return p
	}

	// Checks across settings (the same rules as at startup, plus rules that apply only to changes)
	scalar := func(k string) string {
		v := newV(k)
		if len(v) == 0 {
			return ""
		}
		return v[0]
	}
	for _, e := range m.crossCheck(scalar, newV("allow-host"), p.layers, changed) {
		bad(e)
	}
	if changed["rp-id"] {
		p.res.Warnings = append(p.res.Warnings, "Changing the RP ID makes previously registered passkeys unusable (register again with the new RP ID). While the change awaits confirmation, confirm or revert it with the CLI or the GUI")
	}
	p.res.Restart = p.restart
	p.res.OK = len(p.res.Errors) == 0
	return p
}

// crossCheck checks the complete set of values after the change.
func (m *Manager) crossCheck(get func(string) string, allowHosts []string, layers []Layer, changed map[string]bool) (errs []admin.FieldError) {
	resolve := m.opt.ResolveTailscale
	if resolve == nil {
		resolve = func(v string, _ bool) (string, error) { return v, nil }
	}
	listen, iceIP := get("listen"), get("ice-ip")
	var lip net.IP
	probe := false // whether there is an address to try the ports on
	if m.opt.AlsoListen == "" {
		var err error
		if listen, err = resolve(listen, true); err != nil {
			return []admin.FieldError{fieldErr("listen", "%v", err)}
		}
		if iceIP, err = resolve(iceIP, false); err != nil {
			return []admin.FieldError{fieldErr("ice-ip", "%v", err)}
		}
		// On an allowed network there may be none now; the gateway keeps trying to listen there anyway
		_, onNetwork, err := server.NetworkListenPort(listen)
		if !onNetwork {
			lip, _, err = server.ValidateListen(listen)
		}
		if err != nil {
			return []admin.FieldError{fieldErr("listen", "%v", err)}
		}
		probe = !onNetwork
	}
	// Otherwise, as at startup, Tailscale may be stopped: everything can be changed over the other network
	icePort, _ := strconv.Atoi(get("ice-port"))
	// Whether TLS is used follows the startup rule (non-loopback, or a certificate/key written somewhere)
	cert, key := "", ""
	if !lip.IsLoopback() || present("tls-cert", layers) || present("tls-key", layers) {
		cert, key = get("tls-cert"), get("tls-key")
	}
	cfg := server.Config{Listen: listen, ICEIP: iceIP, ICEPort: icePort, AllowHosts: allowHosts, RPID: get("rp-id"), TLSCert: cert, TLSKey: key,
		AllowNetwork: m.opt.AllowNetwork, AlsoListen: m.opt.AlsoListen}
	plan, err := server.MakePlan(cfg)
	if err != nil {
		errs = append(errs, fieldErr("", "%v", err))
		return errs
	}
	if err := server.CheckHelperTrust(m.opt.HelperTrust, present("host-layout", layers)); err != nil {
		errs = append(errs, fieldErr("host-layout", "%v", err))
	}
	t, _ := time.ParseDuration(get("idle-timeout"))
	w, _ := time.ParseDuration(get("idle-warn"))
	if _, _, err := server.EffectiveIdle(t, w); err != nil {
		errs = append(errs, fieldErr("idle-warn", "%v", err))
	}
	// Rules only for changes: ports below 1024, ports used by other programs
	if changed["listen"] && plan.ListenPort < MinPort {
		errs = append(errs, fieldErr("listen", "ports below 1024 (%d) cannot be used", plan.ListenPort))
	}
	if changed["ice-port"] && icePort < MinPort {
		errs = append(errs, fieldErr("ice-port", "ports below 1024 (%d) cannot be used", icePort))
	}
	if len(errs) > 0 {
		return errs
	}
	var cur server.Info
	if m.info != nil {
		cur = m.info.Info()
	}
	if m.opt.AlsoListen != "" && (changed["listen"] || changed["ice-port"]) {
		if v, err := resolve(listen, true); err == nil {
			if ip, _, err := server.ValidateListen(v); err == nil && server.HasAddr(ip) {
				listen, lip, probe = v, ip, true
			}
		}
		// The gateway tells what is in its settings: "tailscale" is the port it has itself
		if v, err := resolve(cur.Listen, true); err == nil {
			cur.Listen = v
		}
	}
	iceIPUsed := iceIP
	if iceIPUsed == "" || m.opt.AlsoListen != "" {
		iceIPUsed = lip.String()
	}
	iceAddr := net.JoinHostPort(iceIPUsed, strconv.Itoa(icePort))
	if changed["listen"] && probe && !sameAddr(listen, cur.Listen) {
		if err := m.opt.Prober.TCP(listen); err != nil {
			errs = append(errs, fieldErr("listen", "%s is in use by another program (%v)", listen, err))
		}
	}
	if (changed["listen"] || changed["ice-ip"] || changed["ice-port"]) && probe && !sameAddr(iceAddr, cur.ICE) {
		if err := m.opt.Prober.UDP(iceAddr); err != nil {
			errs = append(errs, fieldErr("ice-port", "%s (UDP) is in use by another program (%v)", iceAddr, err))
		} else if err := m.opt.Prober.TCP(iceAddr); err != nil {
			errs = append(errs, fieldErr("ice-port", "%s (TCP) is in use by another program (%v)", iceAddr, err))
		}
	}
	if cert != "" && (changed["listen"] || changed["tls-cert"] || changed["tls-key"]) && m.opt.LoadCert != nil {
		if err := m.opt.LoadCert(cert, key); err != nil {
			errs = append(errs, fieldErr("tls-cert", "%v", err))
		}
	}
	return errs
}

func sameAddr(a, b string) bool {
	if b == "" {
		return false
	}
	ah, ap, err1 := net.SplitHostPort(a)
	bh, bp, err2 := net.SplitHostPort(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	ai, bi := net.ParseIP(ah), net.ParseIP(bh)
	return ap == bp && ai != nil && ai.Equal(bi)
}

type netProber struct{}

func (netProber) TCP(addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return l.Close()
}

func (netProber) UDP(addr string) error {
	c, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// ---- Changes ----

func errResp(code, format string, a ...any) admin.Response {
	return admin.Response{Code: code, Error: fmt.Sprintf(format, a...)}
}

// Set checks and writes changes. If a restart is required and restartOK is false, nothing is written.
func (m *Manager) Set(changes []admin.Change, restartOK bool, by string) admin.Response {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil || m.restarting {
		return errResp("busy", "a change is awaiting confirmation; confirm it (config confirm) or revert it (config revert) first")
	}
	p := m.validateLocked(changes)
	if !p.res.OK {
		r := p.res
		code := "invalid"
		if m.opt.WritePath == "" {
			code = "not_writable"
		}
		for _, e := range r.Errors {
			if e.Message == msgLocked {
				code = "locked"
			}
		}
		return admin.Response{Code: code, Error: joinErrors(r.Errors), Result: &r}
	}
	if p.restart && !restartOK {
		r := p.res
		return admin.Response{Code: "restart_required", Error: "this change requires restarting the gateway (connected clients will be disconnected)", Result: &r}
	}
	old, existed, err := readFile(m.opt.WritePath)
	if err != nil {
		return errResp("", "cannot read settings file %s: %v", m.opt.WritePath, err)
	}
	content := conffile.Edit(old, p.write, p.order)
	if p.restart {
		// The state may belong to another gateway that uses the same state directory with another settings file
		other, err := LoadPending(m.opt.StateDir)
		if err != nil {
			return errResp("", "cannot read the pending state: %v", err)
		}
		if other != nil && other.File != m.opt.WritePath {
			return errResp("busy", "a change to another settings file (%s) is awaiting confirmation; confirm or revert it first", other.File)
		}
		// Save the original content before writing (so it can be restored if the process dies midway)
		pd := &Pending{Version: 1, Phase: PhaseApplying, File: m.opt.WritePath, Backup: string(old), BackupExisted: existed,
			Written: digest(content), Changes: p.res.Changes, By: by, Created: m.opt.Now(), TrialSeconds: int(m.opt.Trial / time.Second)}
		if err := savePending(m.opt.StateDir, pd); err != nil {
			return errResp("", "cannot save the pending state: %v", err)
		}
		if err := conffile.WriteAtomic(m.opt.WritePath, content); err != nil {
			_ = removePending(m.opt.StateDir)
			return errResp("", "cannot write settings file %s: %v", m.opt.WritePath, err)
		}
		m.pending = pd
		m.restarting = true
	} else if err := conffile.WriteAtomic(m.opt.WritePath, content); err != nil {
		return errResp("", "cannot write settings file %s: %v", m.opt.WritePath, err)
	}
	m.opt.Layers = p.layers
	m.opt.Audit("settings_change", map[string]any{"by": orUnknown(by), "restart": p.restart, "changes": p.res.Changes, "file": m.opt.WritePath})
	m.opt.Log.Info("settings changed", "by", orUnknown(by), "restart", p.restart, "keys", keysOf(p.res.Changes))
	r := p.res
	r.Applied = true
	resp := admin.Response{Result: &r}
	if p.restart {
		r.TrialSeconds = int(m.opt.Trial / time.Second)
		resp.After = m.opt.Restart
	} else if m.applier != nil {
		m.applier.ApplyLive(m.Live())
	}
	return resp
}

func readFile(path string) ([]byte, bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return b, err == nil, err
}

func joinErrors(es []admin.FieldError) string {
	var parts []string
	for _, e := range es {
		if e.Key != "" {
			parts = append(parts, e.Key+": "+e.Message)
		} else {
			parts = append(parts, e.Message)
		}
	}
	return strings.Join(parts, "; ")
}

func keysOf(cs []admin.ValueChange) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Key
	}
	return out
}

func orUnknown(by string) string {
	if by == "" {
		return "unknown"
	}
	return by
}

// ---- Pending confirmation ----

// StartAction says how to handle a pending change before starting.
type StartAction int

const (
	StartNormal  StartAction = iota // start as usual
	StartRestart                    // the change was reverted, so restart
)

// Begin reads the pending state before starting. A pending change past its deadline is reverted here (StartRestart).
func (m *Manager) Begin() StartAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := LoadPending(m.opt.StateDir)
	if err != nil {
		m.opt.Log.Warn("cannot read the pending state (ignored)", "err", err)
		return StartNormal
	}
	if p == nil {
		return StartNormal
	}
	if p.File != m.opt.WritePath {
		m.opt.Log.Info("a change to another settings file is pending (left untouched)", "file", p.File)
		return StartNormal
	}
	m.pending = p
	if errors.Is(checkUnedited(p), ErrEdited) { // started with the edited file: there is no change left to try
		m.dropEditedLocked(ReasonStart, "")
		return StartNormal
	}
	if restored(p) { // a revert got halfway before the restart: started with the previous settings already
		if err := m.finishRevertLocked(); err != nil {
			m.revertFailed, m.back = true, true // tried again while running (expire)
		}
		return StartNormal
	}
	if p.Phase == PhaseTrial && !m.opt.Now().Before(p.Deadline) {
		if m.revertLocked(ReasonTimeout, "", "") == nil {
			return StartRestart
		}
		return StartNormal // restarting would only fail again; tried again while running (expire)
	}
	m.opt.Log.Info("a settings change is awaiting confirmation", "phase", p.Phase, "keys", keysOf(p.Changes))
	return StartNormal
}

// finishRevertLocked ends a pending change of which this process uses nothing: it started with the previous settings.
func (m *Manager) finishRevertLocked() error {
	p := m.pending
	if err := removePending(m.opt.StateDir); err != nil {
		m.opt.Log.Error("cannot remove the pending state", "err", err)
		return err
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	m.pending, m.revertFailed, m.back = nil, false, false
	_ = saveLast(m.opt.StateDir, admin.Last{Result: "reverted", Reason: ReasonUnfinished, At: m.opt.Now()})
	m.opt.Audit("settings_revert", map[string]any{"reason": ReasonUnfinished, "changes": p.Changes})
	m.opt.Log.Warn("the previous settings had been restored already; the change is no longer pending", "file", p.File)
	return nil
}

// StartFailed is called when starting fails. If a change is pending, it is reverted and true is returned (the caller
// restarts). If it cannot be reverted, false is returned: restarting at once would fail in the same way.
func (m *Manager) StartFailed(cause error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return false
	}
	return m.revertLocked(ReasonStartFailed, "", cause.Error()) == nil
}

// Listening is called once listening starts. It starts the confirmation period for the new settings (counting down
// to the deadline).
func (m *Manager) Listening() {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pending
	if p == nil {
		return
	}
	if p.Phase == PhaseApplying {
		p.Phase = PhaseTrial
		p.Deadline = m.opt.Now().Add(time.Duration(p.TrialSeconds) * time.Second)
		if err := savePending(m.opt.StateDir, p); err != nil {
			m.opt.Log.Error("cannot save the pending state; reverting", "err", err)
			p.Deadline = m.opt.Now() // over already, also when it has to be tried again
			m.revertOrRetryLocked(ReasonStartFailed, err.Error())
			return
		}
		m.opt.Audit("settings_trial", map[string]any{"deadline": p.Deadline, "changes": p.Changes})
		m.opt.Log.Info("started with the new settings; they will be reverted unless confirmed by the deadline", "deadline", p.Deadline.Format(time.TimeOnly))
	}
	d := p.Deadline.Sub(m.opt.Now())
	m.timer = time.AfterFunc(max(d, 0), m.expire)
}

func (m *Manager) expire() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.opt.Now().Before(m.pending.Deadline) {
		return
	}
	m.revertOrRetryLocked(ReasonTimeout, "")
}

// revertRetry is how long to wait before trying again to revert a change (tests shorten it).
var revertRetry = 30 * time.Second

// revertOrRetryLocked reverts the pending change and restarts. If it cannot be reverted (the settings file cannot be
// written), the gateway keeps running and tries again later.
func (m *Manager) revertOrRetryLocked(reason, cause string) {
	if m.back { // only the state is left to remove
		if m.finishRevertLocked() != nil {
			m.timer = time.AfterFunc(revertRetry, m.expire)
		}
		return
	}
	if m.revertLocked(reason, "", cause) == nil {
		go m.opt.Restart()
		return
	}
	if m.pending == nil {
		return // the file was edited: nothing to try again
	}
	m.timer = time.AfterFunc(revertRetry, m.expire)
}

// Trial returns the pending state (nil if none).
func (m *Manager) Trial() *admin.Trial {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.trialLocked()
}

func (m *Manager) trialLocked() *admin.Trial {
	p := m.pending
	if p == nil {
		return nil
	}
	t := &admin.Trial{Phase: p.Phase, Deadline: p.Deadline, Changes: p.Changes, RevertFailed: m.revertFailed}
	if p.Phase == PhaseTrial {
		t.RemainingMS = max(p.Deadline.Sub(m.opt.Now()).Milliseconds(), 0)
	}
	return t
}

// TrialDeadline returns the deadline of the pending change while listening (to tell clients).
func (m *Manager) TrialDeadline() (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return time.Time{}, false
	}
	return m.pending.Deadline, true
}

// RevertFailed reports whether the pending change could not be reverted so far (it is tried again).
func (m *Manager) RevertFailed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pending != nil && m.revertFailed
}

// Edited reports whether the gateway runs with a change that was neither confirmed nor reverted, because the settings
// file was edited meanwhile. It is over with the next start.
func (m *Manager) Edited() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.edited
}

// ErrNoTrial means there is no change awaiting confirmation.
var ErrNoTrial = server.ErrNoTrial

// Confirm confirms the pending change.
func (m *Manager) Confirm(by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return ErrNoTrial
	}
	if m.back {
		if err := m.finishRevertLocked(); err != nil {
			return fmt.Errorf("the previous settings are in use again, but the state of the change cannot be removed: %w", err)
		}
		return ErrNoTrial
	}
	if m.tried != nil { // a revert got halfway: the settings to keep are no longer in the file
		if err := checkUnedited(m.pending); errors.Is(err, ErrEdited) {
			if derr := m.dropEditedLocked(ReasonRequest, orUnknown(by)); derr != nil {
				return derr
			}
			return err
		} else if err != nil {
			return fmt.Errorf("cannot read the settings file: %w", err)
		}
		if err := conffile.WriteAtomic(m.pending.File, m.tried); err != nil {
			return fmt.Errorf("cannot write the settings file: %w", err)
		}
		m.tried = nil
	} else if restored(m.pending) { // somebody wrote the previous settings back: this process still uses the new ones
		if err := m.dropEditedLocked(ReasonRequest, orUnknown(by)); err != nil {
			return err
		}
		return ErrEdited
	}
	if err := removePending(m.opt.StateDir); err != nil {
		return err
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	changes := m.pending.Changes
	m.pending, m.revertFailed = nil, false
	_ = saveLast(m.opt.StateDir, admin.Last{Result: "confirmed", By: orUnknown(by), At: m.opt.Now()})
	m.opt.Audit("settings_confirm", map[string]any{"by": orUnknown(by), "changes": changes})
	m.opt.Log.Info("settings change confirmed", "by", orUnknown(by))
	return nil
}

// Revert cancels the pending change and restores the previous settings. Afterwards the caller requests a restart
// (in admin, after the response).
func (m *Manager) Revert(by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return ErrNoTrial
	}
	if err := m.revertLocked(ReasonRequest, by, ""); errors.Is(err, ErrEdited) {
		return err
	} else if err != nil {
		return fmt.Errorf("cannot restore the settings file: %w", err)
	}
	return nil
}

// revertLocked restores the settings file from before the pending change, removes the state and records it (the
// caller restarts). After an error the change is still pending and its timer still runs.
func (m *Manager) revertLocked(reason, by, cause string) error {
	p := m.pending
	failed := func(err error) error {
		if !m.revertFailed { // once, not with every new attempt
			m.opt.Audit("settings_revert_failed", map[string]any{"reason": reason, "error": err.Error()})
		}
		m.revertFailed = true
		return err
	}
	tried := m.tried
	if tried == nil && !restored(p) { // the previous settings are nothing to keep
		tried, _ = os.ReadFile(p.File) // on an error there is nothing to keep, and restoring the file is what counts
	}
	if err := restoreFile(p); errors.Is(err, ErrEdited) {
		if derr := m.dropEditedLocked(reason, by); derr != nil {
			return failed(derr)
		}
		return err
	} else if err != nil {
		// Keep the state (tried again later, at the next start or with y2-remotectl recover)
		m.opt.Log.Error("cannot restore the settings file", "file", p.File, "err", err)
		return failed(err)
	}
	if err := removePending(m.opt.StateDir); err != nil {
		// A restart would find the change still pending
		m.opt.Log.Error("cannot remove the pending state", "err", err)
		m.tried = tried
		return failed(fmt.Errorf("the previous settings were written back, but the change is still recorded as pending: %w", err))
	}
	m.tried = nil
	if m.timer != nil {
		m.timer.Stop()
	}
	m.pending = nil
	m.restarting = true
	rec := map[string]any{"reason": reason, "changes": p.Changes}
	if by != "" {
		rec["by"] = by
	}
	if cause != "" {
		rec["error"] = cause
	}
	_ = saveLast(m.opt.StateDir, admin.Last{Result: "reverted", Reason: reason, By: by, Error: cause, At: m.opt.Now()})
	m.opt.Audit("settings_revert", rec)
	m.opt.Log.Warn("settings change reverted; previous settings restored", "reason", reason, "error", cause)
	return nil
}

// dropEditedLocked ends the pending change without touching the settings file, which was edited after the change. The
// gateway keeps the settings it runs with until it is restarted.
func (m *Manager) dropEditedLocked(reason, by string) error {
	p := m.pending
	if err := removePending(m.opt.StateDir); err != nil {
		m.opt.Log.Error("cannot remove the pending state", "err", err)
		return err
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	m.edited = reason != ReasonStart && !m.back
	m.pending, m.tried, m.revertFailed, m.back = nil, nil, false, false
	rec := map[string]any{"reason": reason, "changes": p.Changes}
	if by != "" {
		rec["by"] = by
	}
	_ = saveLast(m.opt.StateDir, admin.Last{Result: ResultEdited, Reason: reason, By: by, At: m.opt.Now()})
	m.opt.Audit("settings_revert_skipped", rec)
	m.opt.Log.Warn("the settings file was edited after the change; it is left as it is, and the change is no longer pending", "file", p.File, "reason", reason)
	return nil
}

// ---- Status ----

// Status returns the gateway's status (status).
func (m *Manager) Status() admin.Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := admin.Status{
		Version: m.opt.Version, PID: os.Getpid(), Started: m.started, ConfigFile: m.opt.WritePath,
		Writable: m.opt.WritePath != "" && m.writableLayer() >= 0, Trial: m.trialLocked(), Last: LoadLast(m.opt.StateDir),
		TrialPeriod: int(m.opt.Trial / time.Second),
	}
	if m.info != nil {
		i := m.info.Info()
		st.URLs, st.Clients, st.Passkeys, st.Helper, st.Sound = i.URLs, i.Clients, i.Passkeys, i.Helper, i.Sound
		st.Network, st.NetworkState, st.TailnetState = i.Network, i.NetworkState, i.TailnetState
	}
	return st
}

// Handle handles admin socket requests (other than enroll).
func (m *Manager) Handle(req admin.Request) admin.Response {
	switch req.Cmd {
	case "status":
		st := m.Status()
		return admin.Response{Status: &st}
	case "config_get":
		return admin.Response{Items: m.Items()}
	case "config_validate":
		r := m.Validate(req.Changes)
		return admin.Response{Result: &r}
	case "config_set":
		return m.Set(req.Changes, req.RestartOK, req.By)
	case "config_confirm":
		if err := m.Confirm(req.By); err != nil {
			if errors.Is(err, ErrNoTrial) {
				return errResp("no_trial", "%v", err)
			}
			return errResp("", "%v", err)
		}
		return admin.Response{}
	case "config_revert":
		if err := m.Revert(req.By); err != nil {
			if errors.Is(err, ErrNoTrial) {
				return errResp("no_trial", "%v", err)
			}
			return errResp("", "%v", err)
		}
		return admin.Response{After: m.opt.Restart}
	}
	return errResp("invalid", "unknown command %q", req.Cmd)
}
