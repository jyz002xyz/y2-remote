// Package ibus は helper-linux を最小限の IBus の入力エンジン（y2-remote-commit）として動かし、
// クライアントで変換した確定文字列を CommitText で渡す（docs/ARCHITECTURE.md、2026-12-14 決定）。
//
//   - IBus のプライベートバス（~/.config/ibus/bus/ のファイルに書かれたアドレス）に、ユーザーの権限だけで接続する
//   - RegisterComponent で、このプロセスをコンポーネント（エンジンのファクトリ）として登録する。
//     システムのファイル（/usr/share/ibus/component など）には書き込まない。登録は接続が切れると消える
//   - エンジンはキーを処理しない（ProcessKeyEvent は常に false＝素通し）。確定文字列を渡すだけ
//   - グローバルエンジンの切り替えと復元は Switcher（switch.go）が行う
package ibus

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// EngineName は登録するエンジンの名前。
const EngineName = "y2-remote-commit"

// ComponentName は登録するコンポーネントの名前。
const ComponentName = "org.freedesktop.IBus.Y2RemoteCommit"

const (
	ibusName      = "org.freedesktop.IBus"
	ibusPath      = "/org/freedesktop/IBus"
	ibusIface     = "org.freedesktop.IBus"
	factoryPath   = "/org/freedesktop/IBus/Factory"
	factoryIface  = "org.freedesktop.IBus.Factory"
	engineIface   = "org.freedesktop.IBus.Engine"
	serviceIface  = "org.freedesktop.IBus.Service"
	propsIface    = "org.freedesktop.DBus.Properties"
	enginePathFmt = "/org/freedesktop/IBus/Engine/y2/%d"
)

// ErrNoFocus は、確定文字列を渡す先（フォーカスのある入力欄）がないこと。
var ErrNoFocus = errors.New("IBus のエンジンにフォーカスのある入力先がありません")

// ---- アドレス ----

// Address は IBus のプライベートバスのアドレスを返す。
// 環境変数 IBUS_ADDRESS があればそれを使い、なければ ~/.config/ibus/bus/<machine-id>-unix-<display> を読む。
// display は WAYLAND_DISPLAY（既定 wayland-0）、なければ DISPLAY の番号。ファイルの IBUS_DAEMON_PID が
// 動いていて、このユーザーのプロセスであることを確かめる。
func Address() (string, error) {
	if a := os.Getenv("IBUS_ADDRESS"); a != "" {
		return a, nil
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	mid, err := machineID()
	if err != nil {
		return "", err
	}
	var tried []string
	for _, d := range displays() {
		p := filepath.Join(cfg, "ibus", "bus", mid+"-unix-"+d)
		tried = append(tried, p)
		addr, pid, err := ParseAddressFile(p)
		if err != nil {
			continue
		}
		if pid > 0 && !ownProcess(pid) {
			return "", fmt.Errorf("%s の ibus-daemon（pid %d）が動いていません", p, pid)
		}
		return addr, nil
	}
	return "", fmt.Errorf("IBus のアドレスのファイルが見つかりません（%s）", strings.Join(tried, "、"))
}

func displays() []string {
	var out []string
	if w := os.Getenv("WAYLAND_DISPLAY"); w != "" && !strings.Contains(w, "/") {
		out = append(out, w)
	}
	out = append(out, "wayland-0")
	if d := os.Getenv("DISPLAY"); d != "" {
		// ":0" や ":0.0" → "0"
		if i := strings.LastIndex(d, ":"); i >= 0 {
			n := d[i+1:]
			if j := strings.Index(n, "."); j >= 0 {
				n = n[:j]
			}
			if n != "" {
				out = append(out, n)
			}
		}
	}
	return out
}

func machineID() (string, error) {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			if s := strings.TrimSpace(string(b)); s != "" {
				return s, nil
			}
		}
	}
	return "", errors.New("machine-id を読めません")
}

// ParseAddressFile は IBus のアドレスのファイル（IBUS_ADDRESS= と IBUS_DAEMON_PID= の行）を読む。
func ParseAddressFile(path string) (addr string, pid int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "#") {
			continue
		}
		if v, ok := strings.CutPrefix(line, "IBUS_ADDRESS="); ok {
			addr = v
		} else if v, ok := strings.CutPrefix(line, "IBUS_DAEMON_PID="); ok {
			pid, _ = strconv.Atoi(v)
		}
	}
	if err := sc.Err(); err != nil {
		return "", 0, err
	}
	if addr == "" {
		return "", 0, fmt.Errorf("%s に IBUS_ADDRESS がありません", path)
	}
	return addr, pid, nil
}

func ownProcess(pid int) bool {
	fi, err := os.Stat("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

// ---- シリアライズ（IBusSerializable の D-Bus 表現） ----

// ibusText は IBusText（"(sa{sv}sv)"、属性は空の IBusAttrList）。
type ibusText struct {
	Type        string
	Attachments map[string]dbus.Variant
	Text        string
	Attrs       dbus.Variant
}

type ibusAttrList struct {
	Type        string
	Attachments map[string]dbus.Variant
	Attrs       []dbus.Variant
}

// NewText は確定文字列を IBusText の variant にする。
func NewText(s string) dbus.Variant {
	return dbus.MakeVariant(ibusText{Type: "IBusText", Attachments: map[string]dbus.Variant{}, Text: s,
		Attrs: dbus.MakeVariant(ibusAttrList{Type: "IBusAttrList", Attachments: map[string]dbus.Variant{}, Attrs: []dbus.Variant{}})})
}

// engineDesc は IBusEngineDesc（ibus-daemon が GetEnginesByNames で返す 18 項目の形。1.5.34 で確認）。
type engineDesc struct {
	Type         string
	Attachments  map[string]dbus.Variant
	Name         string
	LongName     string
	Description  string
	Language     string
	License      string
	Author       string
	Icon         string
	Layout       string
	Rank         uint32
	Hotkeys      string
	Symbol       string
	Setup        string
	LayoutVar    string
	LayoutOption string
	Version      string
	TextDomain   string
	IconPropKey  string
}

// component は IBusComponent。
type component struct {
	Type          string
	Attachments   map[string]dbus.Variant
	Name          string
	Description   string
	Version       string
	License       string
	Author        string
	Homepage      string
	Exec          string
	TextDomain    string
	ObservedPaths []dbus.Variant
	Engines       []dbus.Variant
}

// NewComponent は登録するコンポーネント（エンジン 1 つ）の variant を作る。
func NewComponent() dbus.Variant { return newComponent(ComponentName, EngineName) }

func newComponent(compName, engName string) dbus.Variant {
	desc := engineDesc{Type: "IBusEngineDesc", Attachments: map[string]dbus.Variant{},
		Name: engName, LongName: "y2-remote（確定文字列）", Description: "y2-remote のクライアントで変換した確定文字列を入力する",
		Language: "ja", License: "private", Author: "y2-remote", Icon: "", Layout: "default", Rank: 0,
		Symbol: "Y2", Version: "1"}
	return dbus.MakeVariant(component{Type: "IBusComponent", Attachments: map[string]dbus.Variant{},
		Name: compName, Description: "y2-remote helper-linux", Version: "1", License: "private", Author: "y2-remote",
		Exec: "", ObservedPaths: []dbus.Variant{}, Engines: []dbus.Variant{dbus.MakeVariant(desc)}})
}

// EngineNameOf は IBusEngineDesc の variant からエンジン名を取り出す。
func EngineNameOf(v dbus.Variant) (string, error) {
	st, ok := v.Value().([]any)
	if !ok || len(st) < 3 {
		return "", fmt.Errorf("IBusEngineDesc の形が想定外です（%s）", v.Signature())
	}
	if t, _ := st[0].(string); t != "IBusEngineDesc" {
		return "", fmt.Errorf("IBusEngineDesc ではありません（%v）", st[0])
	}
	name, ok := st[2].(string)
	if !ok {
		return "", errors.New("エンジン名が文字列ではありません")
	}
	return name, nil
}

// ---- エンジン ----

// Engine は y2-remote-commit のエンジンの 1 インスタンス（ibus-daemon が CreateEngine で作る）。
// キーは処理せず、確定文字列を渡すだけ。
type Engine struct {
	path   dbus.ObjectPath
	b      *Bus
	mu     sync.Mutex
	focus  bool
	active bool
}

// ProcessKeyEvent はキーを処理しない（false＝素通し。アプリにそのまま届く）。
func (e *Engine) ProcessKeyEvent(keyval, keycode, state uint32) (bool, *dbus.Error) {
	return false, nil
}

func (e *Engine) FocusIn() *dbus.Error { e.setFocus(true); return nil }

func (e *Engine) FocusOut() *dbus.Error { e.setFocus(false); return nil }

// FocusInId・FocusOutId は FocusId プロパティが true のエンジン向け（このエンジンは false を返すので呼ばれない想定）。
func (e *Engine) FocusInId(objectPath, client string) *dbus.Error { e.setFocus(true); return nil }

func (e *Engine) FocusOutId(objectPath string) *dbus.Error { e.setFocus(false); return nil }

func (e *Engine) Enable() *dbus.Error {
	e.mu.Lock()
	e.active = true
	e.mu.Unlock()
	return nil
}

func (e *Engine) Disable() *dbus.Error {
	e.mu.Lock()
	e.active = false
	e.mu.Unlock()
	return nil
}

func (e *Engine) setFocus(f bool) {
	e.mu.Lock()
	e.focus = f
	e.mu.Unlock()
	e.b.engineFocus(e, f)
}

// 以下は何もしない（呼ばれても失敗させないため）。
func (e *Engine) SetCursorLocation(x, y, w, h int32) *dbus.Error         { return nil }
func (e *Engine) ProcessHandWritingEvent(c []float64) *dbus.Error        { return nil }
func (e *Engine) CancelHandWriting(n uint32) *dbus.Error                 { return nil }
func (e *Engine) SetCapabilities(c uint32) *dbus.Error                   { return nil }
func (e *Engine) PropertyActivate(name string, state uint32) *dbus.Error { return nil }
func (e *Engine) PropertyShow(name string) *dbus.Error                   { return nil }
func (e *Engine) PropertyHide(name string) *dbus.Error                   { return nil }
func (e *Engine) CandidateClicked(index, button, state uint32) *dbus.Error {
	return nil
}
func (e *Engine) Reset() *dbus.Error      { return nil }
func (e *Engine) PageUp() *dbus.Error     { return nil }
func (e *Engine) PageDown() *dbus.Error   { return nil }
func (e *Engine) CursorUp() *dbus.Error   { return nil }
func (e *Engine) CursorDown() *dbus.Error { return nil }
func (e *Engine) SetSurroundingText(text dbus.Variant, cursor, anchor uint32) *dbus.Error {
	return nil
}
func (e *Engine) PanelExtensionReceived(ev dbus.Variant) *dbus.Error    { return nil }
func (e *Engine) PanelExtensionRegisterKeys(d dbus.Variant) *dbus.Error { return nil }

// engineService は org.freedesktop.IBus.Service（Destroy）。
type engineService struct{ e *Engine }

func (s engineService) Destroy() *dbus.Error {
	s.e.b.destroyEngine(s.e)
	return nil
}

// engineProps は org.freedesktop.DBus.Properties。FocusId と ActiveSurroundingText は false。
type engineProps struct{}

func (engineProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	switch name {
	case "FocusId", "ActiveSurroundingText":
		return dbus.MakeVariant(false), nil
	}
	return dbus.Variant{}, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", []any{name})
}

func (engineProps) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	return map[string]dbus.Variant{"FocusId": dbus.MakeVariant(false), "ActiveSurroundingText": dbus.MakeVariant(false)}, nil
}

func (engineProps) Set(iface, name string, v dbus.Variant) *dbus.Error { return nil }

// factory は org.freedesktop.IBus.Factory。
type factory struct{ b *Bus }

func (f factory) CreateEngine(name string) (dbus.ObjectPath, *dbus.Error) {
	if name != f.b.engine {
		return "", dbus.NewError("org.freedesktop.IBus.Error.Failed", []any{"未知のエンジン " + name})
	}
	p, err := f.b.createEngine()
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return p, nil
}

// ---- バス ----

// Bus は IBus のプライベートバスへの接続と、登録したエンジン。
type Bus struct {
	conn   *dbus.Conn
	addr   string
	engine string // 登録したエンジンの名前

	mu      sync.Mutex
	n       int
	engines map[dbus.ObjectPath]*Engine
	focused *Engine // 最後に FocusIn したエンジン（FocusOut で nil）
	latest  *Engine // 最後に作られたエンジン
	focusCh chan struct{}
	changed func(string) // GlobalEngineChanged
}

// Connect は IBus のプライベートバスに接続し、コンポーネントとエンジンを登録する。
// onGlobalEngineChanged は、グローバルエンジンが変わるたびに新しいエンジン名で呼ばれる（nil 可）。
func Connect(addr string, onGlobalEngineChanged func(string)) (*Bus, error) {
	return ConnectAs(addr, ComponentName, EngineName, onGlobalEngineChanged)
}

// ConnectAs は Connect と同じだが、コンポーネントとエンジンの名前を指定する（隔離した ibus-daemon での試験用）。
func ConnectAs(addr, compName, engName string, onGlobalEngineChanged func(string)) (*Bus, error) {
	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, fmt.Errorf("IBus に接続できません: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			conn.Close()
		}
	}()
	if err := conn.Auth(nil); err != nil {
		return nil, fmt.Errorf("IBus の認証に失敗: %w", err)
	}
	if err := conn.Hello(); err != nil {
		return nil, fmt.Errorf("IBus の Hello に失敗: %w", err)
	}
	b := &Bus{conn: conn, addr: addr, engine: engName, engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1), changed: onGlobalEngineChanged}
	if err := conn.Export(factory{b}, factoryPath, factoryIface); err != nil {
		return nil, err
	}
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(ibusIface), dbus.WithMatchMember("GlobalEngineChanged")); err != nil {
		return nil, fmt.Errorf("GlobalEngineChanged を購読できません: %w", err)
	}
	sig := make(chan *dbus.Signal, 16)
	conn.Signal(sig)
	go func() {
		for s := range sig {
			if s.Name == ibusIface+".GlobalEngineChanged" && len(s.Body) == 1 {
				if name, ok := s.Body[0].(string); ok && b.changed != nil {
					b.changed(name)
				}
			}
		}
	}()
	if c := conn.Object(ibusName, ibusPath).Call(ibusIface+".RegisterComponent", 0, newComponent(compName, engName)); c.Err != nil {
		return nil, fmt.Errorf("IBus にエンジンを登録できません: %w", c.Err)
	}
	ok = true
	return b, nil
}

// Dial は IBus のプライベートバスに接続するだけで、コンポーネントを登録しない（グローバルエンジンの読み書き用）。
// 登録した接続を閉じると、デスクトップの ibus-daemon ではグローバルエンジンが外れることがあった（2026-12-15 の実測）。
// その確認と設定し直し、起動時の復元には、この接続を使う。
func Dial(addr string) (*Bus, error) {
	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, fmt.Errorf("IBus に接続できません: %w", err)
	}
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("IBus の認証に失敗: %w", err)
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("IBus の Hello に失敗: %w", err)
	}
	return &Bus{conn: conn, addr: addr, engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}, nil
}

// Close は接続を閉じる（登録したコンポーネントとエンジンは ibus-daemon が破棄する）。
func (b *Bus) Close() error { return b.conn.Close() }

// Alive は接続が切れていないかを返す（ibus-daemon の再起動などで切れる）。
func (b *Bus) Alive() bool { return b.conn.Connected() }

// GlobalEngine は現在のグローバルエンジンの名前を返す（なければ ""）。
func (b *Bus) GlobalEngine() (string, error) {
	v, err := b.conn.Object(ibusName, ibusPath).GetProperty(ibusIface + ".GlobalEngine")
	if err != nil {
		// エンジンが未設定のときはエラーになる
		if strings.Contains(err.Error(), "No global engine") || strings.Contains(err.Error(), "not set") {
			return "", nil
		}
		return "", err
	}
	if inner, ok := v.Value().(dbus.Variant); ok {
		v = inner
	}
	return EngineNameOf(v)
}

// SetGlobalEngine はグローバルエンジンを切り替える。
func (b *Bus) SetGlobalEngine(name string) error {
	return b.conn.Object(ibusName, ibusPath).Call(ibusIface+".SetGlobalEngine", 0, name).Err
}

// WaitFocus は、y2-remote-commit のエンジンがフォーカスを得るまで最大 d 待つ。
func (b *Bus) WaitFocus(d time.Duration) bool {
	deadline := time.After(d)
	for {
		b.mu.Lock()
		f := b.focused != nil
		b.mu.Unlock()
		if f {
			return true
		}
		select {
		case <-b.focusCh:
		case <-deadline:
			return false
		}
	}
}

// Commit は確定文字列を、フォーカスのあるエンジン（なければ最後に作られたエンジン）から CommitText で渡す。
func (b *Bus) Commit(text string) error {
	b.mu.Lock()
	e := b.focused
	if e == nil {
		e = b.latest
	}
	b.mu.Unlock()
	if e == nil {
		return ErrNoFocus
	}
	return b.conn.Emit(e.path, engineIface+".CommitText", NewText(text))
}

// Focused は、フォーカスのあるエンジンがあるかを返す。
func (b *Bus) Focused() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.focused != nil
}

func (b *Bus) createEngine() (dbus.ObjectPath, error) {
	b.mu.Lock()
	b.n++
	e := &Engine{path: dbus.ObjectPath(fmt.Sprintf(enginePathFmt, b.n)), b: b}
	b.engines[e.path] = e
	b.latest = e
	b.mu.Unlock()
	if err := b.conn.Export(e, e.path, engineIface); err != nil {
		return "", err
	}
	if err := b.conn.Export(engineService{e}, e.path, serviceIface); err != nil {
		return "", err
	}
	if err := b.conn.Export(engineProps{}, e.path, propsIface); err != nil {
		return "", err
	}
	return e.path, nil
}

func (b *Bus) destroyEngine(e *Engine) {
	b.mu.Lock()
	delete(b.engines, e.path)
	if b.focused == e {
		b.focused = nil
	}
	if b.latest == e {
		b.latest = nil
	}
	b.mu.Unlock()
	for _, iface := range []string{engineIface, serviceIface, propsIface} {
		_ = b.conn.Export(nil, e.path, iface)
	}
}

func (b *Bus) engineFocus(e *Engine, f bool) {
	b.mu.Lock()
	if f {
		b.focused = e
	} else if b.focused == e {
		b.focused = nil
	}
	b.mu.Unlock()
	if f {
		select {
		case b.focusCh <- struct{}{}:
		default:
		}
	}
}
