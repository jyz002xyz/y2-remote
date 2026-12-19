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

// 確定待ちの時間の既定と範囲（-settings-trial）
const (
	DefaultTrial = 2 * time.Minute
	MinTrial     = 3 * time.Second
	MaxTrial     = 30 * time.Minute
)

// 層の名前（値の出どころ。後のものが前のものを上書きする）
const (
	SourceDefault     = "default"
	SourceSystem      = "system"       // /etc/y2-remote/gateway.conf
	SourceUser        = "user"         // ~/.config/y2-remote/gateway.conf
	SourceFile        = "file"         // -config で指定したファイル
	SourceCommandLine = "command-line" // コマンドラインのフラグ
)

// Layer は値の層（1 つの設定ファイルかコマンドライン）。
type Layer struct {
	Source string
	Path   string
	Values map[string][]string
}

// Live は、再起動せずに反映する設定（server.Server.ApplyLive に渡す）。
type Live = server.Live

// Applier は即時の設定を反映する（server.Server）。
type Applier interface {
	ApplyLive(Live)
}

// Info はゲートウェイの今の状態（status。server.Server）。
type Info interface {
	Info() server.Info
}

// Prober は、ポートが空いているかを確かめる（試験で置き換える）。
type Prober interface {
	TCP(addr string) error
	UDP(addr string) error
}

// Options は Manager の作り方。
type Options struct {
	Defaults  map[string]string // 項目の既定値（フラグの既定）
	Layers    []Layer           // 読んだ順（system・user・file・command-line）
	WritePath string            // 変更を書く設定ファイル（空なら変更を断る）
	StateDir  string            // 確定待ちの状態の置き場所
	Trial     time.Duration     // 確定待ちの時間
	Version   string

	Now              func() time.Time
	Audit            func(event string, fields map[string]any)
	Prober           Prober
	ResolveTailscale func(v string, withPort bool) (string, error)
	LoadCert         func(cert, key string) error
	Restart          func() // 再起動を求める（gateway の main）
	Log              *slog.Logger
}

// Manager は設定の読み書きと、確定待ちの状態を持つ。
type Manager struct {
	opt Options

	mu      sync.Mutex
	applier Applier
	info    Info
	pending *Pending // 確定待ち（なければ nil）
	timer   *time.Timer
	started time.Time
	// restarting は再起動を求めた後（ほかの変更を断る）
	restarting bool
}

// New は Manager を作る。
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

// ValidateTrial は -settings-trial の値を確かめる。
func ValidateTrial(d time.Duration) error {
	if d < MinTrial || d > MaxTrial {
		return fmt.Errorf("確定待ちの時間は %v〜%v にしてください（指定: %v）", MinTrial, MaxTrial, d)
	}
	return nil
}

// Attach は、起動した server を結び付ける（即時の反映と状態の取得）。
func (m *Manager) Attach(a Applier, i Info) {
	m.mu.Lock()
	m.applier, m.info = a, i
	m.mu.Unlock()
	if a != nil {
		a.ApplyLive(m.Live())
	}
}

// ---- 値 ----

func (m *Manager) writableLayer() int {
	for i, l := range m.opt.Layers {
		if l.Path != "" && l.Path == m.opt.WritePath {
			return i
		}
	}
	return -1
}

// effective は、層を重ねた今の値を返す（並びの項目は全層を足す。フラグの複数指定と同じ）。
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

// present は、項目がどれかの層（既定以外）に書かれているか。
func present(key string, layers []Layer) bool {
	for _, l := range layers {
		if _, ok := l.Values[key]; ok {
			return true
		}
	}
	return false
}

// Items は全項目の今の値（config_get）。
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

// Live は即時の設定の今の値を返す。
func (m *Manager) Live() Live {
	return liveFrom(func(k string) string { return m.scalar(k) })
}

func liveFrom(get func(string) string) Live {
	t, _ := time.ParseDuration(get("idle-timeout"))
	w, _ := time.ParseDuration(get("idle-warn"))
	t, w, _ = server.EffectiveIdle(t, w)
	b := func(k string) bool { v, _ := strconv.ParseBool(get(k)); return v }
	return Live{
		IdleTimeout: t, IdleWarn: w, HostLayout: get("host-layout"),
		Client: server.ClientDefaults{
			LowLatency: b("client-low-latency"), CursorLocal: b("client-cursor-local"), HUDDetails: b("client-hud-details"),
			TextMethod: get("client-text-method"),
		},
	}
}

// ---- 検証 ----

// plan は検証の結果と、書き込みに要るもの。
type plan struct {
	res     admin.Result
	write   map[string][]string // 書き込む層の、キーごとの新しい行（nil は行を消す）
	order   []string
	layers  []Layer // 変更後の層
	restart bool
}

func fieldErr(key, format string, a ...any) admin.FieldError {
	return admin.FieldError{Key: key, Message: fmt.Sprintf(format, a...)}
}

// Validate は変更を確かめる（書かない）。
func (m *Manager) Validate(changes []admin.Change) admin.Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.validateLocked(changes).res
}

func (m *Manager) validateLocked(changes []admin.Change) *plan {
	p := &plan{write: map[string][]string{}}
	bad := func(e admin.FieldError) { p.res.Errors = append(p.res.Errors, e) }
	if len(changes) == 0 {
		bad(fieldErr("", "変更する項目がありません"))
		return p
	}
	wl := m.writableLayer()
	if m.opt.WritePath == "" || wl < 0 {
		bad(fieldErr("", "設定ファイルを使わない起動（-config none）なので、設定を変えられません"))
		return p
	}
	// 変更後の層を作る（書き込む層だけを差し替える）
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
			bad(fieldErr(c.Key, "%s は管理用ソケットからは変えられません（設定ファイルかフラグで変えてください）", c.Key))
			continue
		case it == nil:
			bad(fieldErr(c.Key, "知らない項目です"))
			continue
		case seen[c.Key]:
			bad(fieldErr(c.Key, "同じ項目が 2 回あります"))
			continue
		case m.locked(c.Key):
			bad(fieldErr(c.Key, "コマンドラインのフラグで指定されているので、変えても効きません"))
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
					bad(fieldErr(c.Key, "%s が重なっています", n))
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

	// 変更前後の値
	get := func(layers []Layer) func(string) []string {
		return func(k string) []string { v, _ := effective(itemByKey[k], m.opt.Defaults, layers); return v }
	}
	oldV, newV := get(m.opt.Layers), get(p.layers)
	changed := map[string]bool{}
	for _, k := range p.order {
		o, n := strings.Join(oldV(k), ","), strings.Join(newV(k), ",")
		if o == n {
			// 今の値と同じ（ファイルの行だけが変わる）。書くが、変更としては数えない
			continue
		}
		it := itemByKey[k]
		if it.secret {
			o, n = "（秘密のため省略）", "（秘密のため省略）"
		}
		p.res.Changes = append(p.res.Changes, admin.ValueChange{Key: k, Old: o, New: n})
		if o != n {
			changed[k] = true
			if it.restart {
				p.restart = true
			}
		}
		if it.list() && present(k, m.opt.Layers[:wl]) {
			p.res.Warnings = append(p.res.Warnings, fmt.Sprintf("%s はシステムの設定にも書かれているので、その値は残ります", k))
		}
	}
	if len(p.res.Changes) == 0 {
		bad(fieldErr("", "値が今と同じです"))
		return p
	}

	// 項目をまたぐ確認（起動のときと同じ規則と、変更のときだけの規則）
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
		p.res.Warnings = append(p.res.Warnings, "RP ID を変えると、それまでに登録したパスキーは使えません（新しい RP ID で登録し直す）。確定待ちの間は、CLI か GUI で確定・取り消しをしてください")
	}
	p.res.Restart = p.restart
	p.res.OK = len(p.res.Errors) == 0
	return p
}

// crossCheck は、変更後の値全体を確かめる。
func (m *Manager) crossCheck(get func(string) string, allowHosts []string, layers []Layer, changed map[string]bool) (errs []admin.FieldError) {
	resolve := m.opt.ResolveTailscale
	if resolve == nil {
		resolve = func(v string, _ bool) (string, error) { return v, nil }
	}
	listen, err := resolve(get("listen"), true)
	if err != nil {
		return []admin.FieldError{fieldErr("listen", "%v", err)}
	}
	iceIP, err := resolve(get("ice-ip"), false)
	if err != nil {
		return []admin.FieldError{fieldErr("ice-ip", "%v", err)}
	}
	icePort, _ := strconv.Atoi(get("ice-port"))
	lip, lport, err := server.ValidateListen(listen)
	if err != nil {
		return []admin.FieldError{fieldErr("listen", "%v", err)}
	}
	// TLS にするかは起動のときと同じ（ループバック以外か、証明書・鍵がどこかに書かれているとき）
	cert, key := "", ""
	if !lip.IsLoopback() || present("tls-cert", layers) || present("tls-key", layers) {
		cert, key = get("tls-cert"), get("tls-key")
	}
	cfg := server.Config{Listen: listen, ICEIP: iceIP, ICEPort: icePort, AllowHosts: allowHosts, RPID: get("rp-id"), TLSCert: cert, TLSKey: key}
	if _, err := server.MakePlan(cfg); err != nil {
		errs = append(errs, fieldErr("", "%v", err))
		return errs
	}
	t, _ := time.ParseDuration(get("idle-timeout"))
	w, _ := time.ParseDuration(get("idle-warn"))
	if _, _, err := server.EffectiveIdle(t, w); err != nil {
		errs = append(errs, fieldErr("idle-warn", "%v", err))
	}
	// 変更のときだけの規則：1024 未満のポート、ほかのプログラムが使っているポート
	if changed["listen"] && lport < MinPort {
		errs = append(errs, fieldErr("listen", "1024 未満のポート（%d）は使えません", lport))
	}
	if changed["ice-port"] && icePort < MinPort {
		errs = append(errs, fieldErr("ice-port", "1024 未満のポート（%d）は使えません", icePort))
	}
	if len(errs) > 0 {
		return errs
	}
	var cur server.Info
	if m.info != nil {
		cur = m.info.Info()
	}
	iceIPUsed := iceIP
	if iceIPUsed == "" {
		iceIPUsed = lip.String()
	}
	iceAddr := net.JoinHostPort(iceIPUsed, strconv.Itoa(icePort))
	if (changed["listen"]) && !sameAddr(listen, cur.Listen) {
		if err := m.opt.Prober.TCP(listen); err != nil {
			errs = append(errs, fieldErr("listen", "%s はほかのプログラムが使っています（%v）", listen, err))
		}
	}
	if (changed["listen"] || changed["ice-ip"] || changed["ice-port"]) && !sameAddr(iceAddr, cur.ICE) {
		if err := m.opt.Prober.UDP(iceAddr); err != nil {
			errs = append(errs, fieldErr("ice-port", "%s（UDP）はほかのプログラムが使っています（%v）", iceAddr, err))
		} else if err := m.opt.Prober.TCP(iceAddr); err != nil {
			errs = append(errs, fieldErr("ice-port", "%s（TCP）はほかのプログラムが使っています（%v）", iceAddr, err))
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

// ---- 変更 ----

func errResp(code, format string, a ...any) admin.Response {
	return admin.Response{Code: code, Error: fmt.Sprintf(format, a...)}
}

// Set は変更を確かめて書く。再起動が要るのに restartOK が偽なら書かない。
func (m *Manager) Set(changes []admin.Change, restartOK bool, by string) admin.Response {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending != nil || m.restarting {
		return errResp("busy", "確定待ちの変更があります。先に確定（config confirm）か取り消し（config revert）をしてください")
	}
	p := m.validateLocked(changes)
	if !p.res.OK {
		r := p.res
		code := "invalid"
		if m.opt.WritePath == "" {
			code = "not_writable"
		}
		for _, e := range r.Errors {
			if strings.Contains(e.Message, "コマンドラインのフラグ") {
				code = "locked"
			}
		}
		return admin.Response{Code: code, Error: joinErrors(r.Errors), Result: &r}
	}
	if p.restart && !restartOK {
		r := p.res
		return admin.Response{Code: "restart_required", Error: "この変更にはゲートウェイの再起動が要ります（接続中の端末は切れます）", Result: &r}
	}
	old, existed, err := readFile(m.opt.WritePath)
	if err != nil {
		return errResp("", "設定ファイル %s を読めません: %v", m.opt.WritePath, err)
	}
	content := conffile.Edit(old, p.write, p.order)
	if p.restart {
		// 先に元の内容を残してから書く（途中で落ちても戻せるように）
		pd := &Pending{Version: 1, Phase: PhaseApplying, File: m.opt.WritePath, Backup: string(old), BackupExisted: existed,
			Changes: p.res.Changes, By: by, Created: m.opt.Now(), TrialSeconds: int(m.opt.Trial / time.Second)}
		if err := savePending(m.opt.StateDir, pd); err != nil {
			return errResp("", "確定待ちの状態を保存できません: %v", err)
		}
		if err := conffile.WriteAtomic(m.opt.WritePath, content); err != nil {
			_ = removePending(m.opt.StateDir)
			return errResp("", "設定ファイル %s を書けません: %v", m.opt.WritePath, err)
		}
		m.pending = pd
		m.restarting = true
	} else if err := conffile.WriteAtomic(m.opt.WritePath, content); err != nil {
		return errResp("", "設定ファイル %s を書けません: %v", m.opt.WritePath, err)
	}
	m.opt.Layers = p.layers
	m.opt.Audit("settings_change", map[string]any{"by": orUnknown(by), "restart": p.restart, "changes": p.res.Changes, "file": m.opt.WritePath})
	m.opt.Log.Info("設定を変えました", "by", orUnknown(by), "restart", p.restart, "keys", keysOf(p.res.Changes))
	r := p.res
	r.Applied = true
	resp := admin.Response{Result: &r}
	if p.restart {
		r.TrialSeconds = int(m.opt.Trial / time.Second)
		resp.After = m.opt.Restart
	} else if m.applier != nil {
		m.applier.ApplyLive(liveFrom(m.scalarLocked))
	}
	return resp
}

func (m *Manager) scalarLocked(k string) string { return m.scalar(k) }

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
	return strings.Join(parts, "。")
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

// ---- 確定待ち ----

// StartAction は、起動の前の確定待ちの扱い。
type StartAction int

const (
	StartNormal  StartAction = iota // そのまま起動する
	StartRestart                    // 元に戻したので、起動し直す
)

// Begin は、起動の前に確定待ちの状態を読む。期限を過ぎた確定待ちは、ここで元に戻す（StartRestart）。
func (m *Manager) Begin() StartAction {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := LoadPending(m.opt.StateDir)
	if err != nil {
		m.opt.Log.Warn("確定待ちの状態を読めません（無視します）", "err", err)
		return StartNormal
	}
	if p == nil {
		return StartNormal
	}
	if p.File != m.opt.WritePath {
		m.opt.Log.Info("ほかの設定ファイルの確定待ちがあります（触れません）", "file", p.File)
		return StartNormal
	}
	m.pending = p
	if p.Phase == PhaseTrial && !m.opt.Now().Before(p.Deadline) {
		m.revertLocked(ReasonTimeout, "", "")
		return StartRestart
	}
	m.opt.Log.Info("確定待ちの変更があります", "phase", p.Phase, "keys", keysOf(p.Changes))
	return StartNormal
}

// StartFailed は、起動に失敗したときに呼ぶ。確定待ちなら元に戻して true を返す（呼び出し側は起動し直す）。
func (m *Manager) StartFailed(cause error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil {
		return false
	}
	m.revertLocked(ReasonStartFailed, "", cause.Error())
	return true
}

// Listening は、待ち受けを始めたときに呼ぶ。新しい設定の確定待ちを始める（期限を数える）。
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
			m.opt.Log.Error("確定待ちの状態を保存できません。元に戻します", "err", err)
			m.revertLocked(ReasonStartFailed, "", err.Error())
			go m.opt.Restart()
			return
		}
		m.opt.Audit("settings_trial", map[string]any{"deadline": p.Deadline, "changes": p.Changes})
		m.opt.Log.Info("新しい設定で起動しました。期限までに確定しないと元に戻します", "deadline", p.Deadline.Format(time.TimeOnly))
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
	m.revertLocked(ReasonTimeout, "", "")
	go m.opt.Restart()
}

// Trial は確定待ちの状態を返す（なければ nil）。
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
	t := &admin.Trial{Phase: p.Phase, Deadline: p.Deadline, Changes: p.Changes}
	if p.Phase == PhaseTrial {
		t.RemainingMS = max(p.Deadline.Sub(m.opt.Now()).Milliseconds(), 0)
	}
	return t
}

// TrialDeadline は、確定待ち（待ち受け中）の期限を返す（クライアントに知らせる）。
func (m *Manager) TrialDeadline() (time.Time, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return time.Time{}, false
	}
	return m.pending.Deadline, true
}

// ErrNoTrial は、確定待ちの変更がないことを表す。
var ErrNoTrial = errors.New("確定待ちの変更はありません")

// Confirm は確定待ちを確定する。
func (m *Manager) Confirm(by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return ErrNoTrial
	}
	if err := removePending(m.opt.StateDir); err != nil {
		return err
	}
	if m.timer != nil {
		m.timer.Stop()
	}
	changes := m.pending.Changes
	m.pending = nil
	_ = saveLast(m.opt.StateDir, admin.Last{Result: "confirmed", By: orUnknown(by), At: m.opt.Now()})
	m.opt.Audit("settings_confirm", map[string]any{"by": orUnknown(by), "changes": changes})
	m.opt.Log.Info("設定の変更を確定しました", "by", orUnknown(by))
	return nil
}

// Revert は確定待ちを取り消して元の設定に戻す。戻したら呼び出し側が再起動を求める（admin では応答の後）。
func (m *Manager) Revert(by string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pending == nil || m.pending.Phase != PhaseTrial || m.restarting {
		return ErrNoTrial
	}
	m.revertLocked(ReasonRequest, by, "")
	return nil
}

// revertLocked は、設定ファイルを確定待ちの前に戻し、状態を消して記録する（再起動は呼び出し側）。
func (m *Manager) revertLocked(reason, by, cause string) {
	p := m.pending
	if m.timer != nil {
		m.timer.Stop()
	}
	if err := restoreFile(p); err != nil {
		// 戻せなければ状態は残す（次の起動か y2-remotectl recover でやり直す）
		m.opt.Log.Error("設定ファイルを元に戻せません", "file", p.File, "err", err)
		m.opt.Audit("settings_revert_failed", map[string]any{"reason": reason, "error": err.Error()})
		return
	}
	if err := removePending(m.opt.StateDir); err != nil {
		m.opt.Log.Error("確定待ちの状態を消せません", "err", err)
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
	m.opt.Log.Warn("設定の変更を取り消し、元の設定に戻しました", "reason", reason, "error", cause)
}

// ---- 状態 ----

// Status はゲートウェイの状態（status）。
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
		st.URLs, st.Clients, st.Helper = i.URLs, i.Clients, i.Helper
	}
	return st
}

// Handle は管理用ソケットの要求（enroll 以外）を処理する。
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
	return errResp("invalid", "未知のコマンド %q", req.Cmd)
}
