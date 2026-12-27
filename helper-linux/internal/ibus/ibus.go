// Package ibus runs helper-linux as a minimal IBus input engine (y2-remote-commit) and delivers the committed text
// converted on the client with CommitText (docs/ARCHITECTURE.md, decided 2026-12-14).
//
//   - It connects to the IBus private bus (the address written in a file under ~/.config/ibus/bus/) with only the
//     user's privileges
//   - It registers this process as a component (an engine factory) with RegisterComponent. It does not write system
//     files (such as /usr/share/ibus/component). The registration disappears when the connection drops
//   - The engine does not process keys (ProcessKeyEvent always returns false, i.e. passes them through). It only
//     delivers committed text
//   - Switching and restoring the global engine is done by Switcher (switch.go)
package ibus

import (
	"bufio"
	"context"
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

// EngineName is the name of the engine to register.
const EngineName = "y2-remote-commit"

// ComponentName is the name of the component to register.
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

// ErrNoFocus means there is nowhere to deliver committed text (no focused input field).
var ErrNoFocus = errors.New("the IBus engine has no focused input target")

// ---- Address ----

// Address returns the address of the IBus private bus.
// It uses the IBUS_ADDRESS environment variable if set, otherwise reads
// ~/.config/ibus/bus/<machine-id>-unix-<display>. display is WAYLAND_DISPLAY (default wayland-0), or else the number
// of DISPLAY. It checks that the IBUS_DAEMON_PID in the file is running and is a process of this user.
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
			return "", fmt.Errorf("ibus-daemon of %s (pid %d) is not running", p, pid)
		}
		return addr, nil
	}
	return "", fmt.Errorf("IBus address file not found (%s)", strings.Join(tried, ", "))
}

func displays() []string {
	var out []string
	if w := os.Getenv("WAYLAND_DISPLAY"); w != "" && !strings.Contains(w, "/") {
		out = append(out, w)
	}
	out = append(out, "wayland-0")
	if d := os.Getenv("DISPLAY"); d != "" {
		// ":0" or ":0.0" -> "0"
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
	return "", errors.New("cannot read machine-id")
}

// ParseAddressFile reads an IBus address file (IBUS_ADDRESS= and IBUS_DAEMON_PID= lines).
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
		return "", 0, fmt.Errorf("no IBUS_ADDRESS in %s", path)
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

// ---- Serialization (D-Bus representation of IBusSerializable) ----

// ibusText is an IBusText ("(sa{sv}sv)", with an empty IBusAttrList as attributes).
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

// NewText turns committed text into an IBusText variant.
func NewText(s string) dbus.Variant {
	return dbus.MakeVariant(ibusText{Type: "IBusText", Attachments: map[string]dbus.Variant{}, Text: s,
		Attrs: dbus.MakeVariant(ibusAttrList{Type: "IBusAttrList", Attachments: map[string]dbus.Variant{}, Attrs: []dbus.Variant{}})})
}

// engineDesc is an IBusEngineDesc (the 18-field form ibus-daemon returns from GetEnginesByNames; checked with 1.5.34).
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

// component is an IBusComponent.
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

// NewComponent creates the variant of the component to register (one engine).
func NewComponent() dbus.Variant { return newComponent(ComponentName, EngineName) }

func newComponent(compName, engName string) dbus.Variant {
	desc := engineDesc{Type: "IBusEngineDesc", Attachments: map[string]dbus.Variant{},
		Name: engName, LongName: "y2-remote (committed text)", Description: "Enters committed text converted on the y2-remote client",
		Language: "ja", License: "private", Author: "y2-remote", Icon: "", Layout: "default", Rank: 0,
		Symbol: "Y2", Version: "1"}
	return dbus.MakeVariant(component{Type: "IBusComponent", Attachments: map[string]dbus.Variant{},
		Name: compName, Description: "y2-remote helper-linux", Version: "1", License: "private", Author: "y2-remote",
		Exec: "", ObservedPaths: []dbus.Variant{}, Engines: []dbus.Variant{dbus.MakeVariant(desc)}})
}

// EngineNameOf extracts the engine name from an IBusEngineDesc variant.
func EngineNameOf(v dbus.Variant) (string, error) {
	st, ok := v.Value().([]any)
	if !ok || len(st) < 3 {
		return "", fmt.Errorf("unexpected IBusEngineDesc shape (%s)", v.Signature())
	}
	if t, _ := st[0].(string); t != "IBusEngineDesc" {
		return "", fmt.Errorf("not an IBusEngineDesc (%v)", st[0])
	}
	name, ok := st[2].(string)
	if !ok {
		return "", errors.New("engine name is not a string")
	}
	return name, nil
}

// ---- Engine ----

// Engine is one instance of the y2-remote-commit engine (created by ibus-daemon with CreateEngine).
// It does not process keys; it only delivers committed text.
type Engine struct {
	path      dbus.ObjectPath
	b         *Bus
	outAt     uint32 // serial of the newest FocusOut (guarded by Bus.mu)
	mu        sync.Mutex
	active    bool
	purpose   uint32 // content type purpose of the input field (the property ContentType)
	purposeAt uint32 // serial of the call that set it
}

// The D-Bus library runs every incoming call in a goroutine of its own, so calls that ibus-daemon sends one right after
// the other can be handled in another order: a FocusOut and the FocusIn after it left the engine without focus, and
// committed text was dropped (measured 2026-12-26). The calls of ibus-daemon itself have growing serials, so what the
// newest call says counts. Calls that it only passes on have the serials of their senders: they are ignored.

// fromDaemon reports whether m was sent by ibus-daemon itself. When it passes on a call of another connection, it sets
// the sender to that connection's unique name (":1.5"); its own calls have "org.freedesktop.DBus".
func fromDaemon(m dbus.Message) bool {
	s, _ := m.Headers[dbus.FieldSender].Value().(string)
	return !strings.HasPrefix(s, ":")
}

// newer reports whether serial a was sent after b (0: no call yet). Serials wrap around.
func newer(a, b uint32) bool { return b == 0 || int32(a-b) > 0 }

// Input purposes (IBusInputPurpose) that mark a secure input field (docs/SECURE-INPUT.md).
const (
	PurposePassword = 8
	PurposePIN      = 9
)

// setPurpose records the purpose of the focused input field (IBusInputPurpose). Password and PIN fields make the scene
// "password".
func (e *Engine) setPurpose(serial, purpose uint32) {
	e.mu.Lock()
	if newer(serial, e.purposeAt) {
		e.purpose, e.purposeAt = purpose, serial
	}
	e.mu.Unlock()
	e.b.updatePassword()
	e.b.wake()
}

func (e *Engine) purposeKnown() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.purposeAt != 0
}

func (e *Engine) isPassword() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.purpose == PurposePassword || e.purpose == PurposePIN
}

// ProcessKeyEvent does not process keys (false = pass through; they reach the application unchanged).
func (e *Engine) ProcessKeyEvent(keyval, keycode, state uint32) (bool, *dbus.Error) {
	return false, nil
}

func (e *Engine) FocusIn(m dbus.Message) *dbus.Error {
	if fromDaemon(m) {
		e.b.engineFocus(e, m.Serial(), true)
	}
	return nil
}

func (e *Engine) FocusOut(m dbus.Message) *dbus.Error {
	if fromDaemon(m) {
		e.b.engineFocus(e, m.Serial(), false)
	}
	return nil
}

// FocusInId and FocusOutId are for engines whose FocusId property is true (this engine returns false, so they are
// not expected to be called).
func (e *Engine) FocusInId(m dbus.Message, objectPath, client string) *dbus.Error {
	return e.FocusIn(m)
}

func (e *Engine) FocusOutId(m dbus.Message, objectPath string) *dbus.Error { return e.FocusOut(m) }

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

// The following do nothing (so calls do not fail).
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

// engineService is org.freedesktop.IBus.Service (Destroy).
type engineService struct{ e *Engine }

func (s engineService) Destroy(m dbus.Message) *dbus.Error {
	if fromDaemon(m) {
		s.e.b.destroyEngine(s.e)
	}
	return nil
}

// engineProps is org.freedesktop.DBus.Properties. FocusId and ActiveSurroundingText are false. ibus-daemon sets
// ContentType to the purpose and the hints of the input field, only when they differ from what it set last.
type engineProps struct{ e *Engine }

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

func (p engineProps) Set(m dbus.Message, iface, name string, v dbus.Variant) *dbus.Error {
	if iface != engineIface || name != "ContentType" || !fromDaemon(m) {
		return nil
	}
	if t, ok := v.Value().([]any); ok && len(t) == 2 { // (uu): purpose, hints
		if purpose, ok := t[0].(uint32); ok {
			p.e.setPurpose(m.Serial(), purpose)
		}
	}
	return nil
}

// factory is org.freedesktop.IBus.Factory.
type factory struct{ b *Bus }

func (f factory) CreateEngine(name string) (dbus.ObjectPath, *dbus.Error) {
	if name != f.b.engine {
		return "", dbus.NewError("org.freedesktop.IBus.Error.Failed", []any{"unknown engine " + name})
	}
	p, err := f.b.createEngine()
	if err != nil {
		return "", dbus.MakeFailedError(err)
	}
	return p, nil
}

// ---- Bus ----

// Bus is a connection to the IBus private bus and the registered engines.
type Bus struct {
	conn   *dbus.Conn
	addr   string
	engine string // name of the registered engine

	mu      sync.Mutex
	n       int
	engines map[dbus.ObjectPath]*Engine
	lastIn  *Engine // engine that last got FocusIn; it has the focus unless a FocusOut came after that (focusedLocked)
	inAt    uint32  // serial of that FocusIn
	latest  *Engine // engine created last
	focusCh chan struct{}
	changed func(string) // GlobalEngineChanged

	pmu      sync.Mutex  // guards the following; held while pwWatch runs, so changes are reported in order
	password bool        // the focused engine's field is a password or PIN field
	pwHold   *time.Timer // password is about to become false
	pwWatch  func(bool)
	reported bool // what pwWatch was told last
	looking  bool // between BeginLook and EndLook

	fieldWatch func(bool) // WatchField; also guarded by pmu, and called with it held
	fieldTold  bool       // what fieldWatch was told last
}

// passwordHold is how long a password field is still reported after the engine lost it. With every character typed
// into such a field, Chromium makes it an ordinary field and a password field again within a few milliseconds, and
// GNOME Shell then selects another engine.
var passwordHold = 150 * time.Millisecond

// SettlePassword waits until it is clear whether a password field that the engine lost is really gone.
func (b *Bus) SettlePassword() {
	for range 20 {
		b.pmu.Lock()
		pending := b.pwHold != nil
		b.pmu.Unlock()
		if !pending {
			return
		}
		time.Sleep(passwordHold / 10)
	}
}

// AwaitPassword waits up to d for Password to become true, and returns it. Once true, it stays so for passwordHold.
func (b *Bus) AwaitPassword(d time.Duration) bool {
	for end := time.Now().Add(d); ; time.Sleep(5 * time.Millisecond) {
		if p := b.Password(); p || !time.Now().Before(end) {
			return p
		}
	}
}

// Password reports whether the focused input field is a password or PIN field.
func (b *Bus) Password() bool {
	b.pmu.Lock()
	defer b.pmu.Unlock()
	return b.password
}

// WatchPassword sets fn to be called whenever Password changes, and at once if Password is true (nil stops).
func (b *Bus) WatchPassword(fn func(bool)) {
	b.pmu.Lock()
	defer b.pmu.Unlock()
	b.pwWatch, b.reported = fn, false
	b.reportLocked()
}

// reportLocked tells pwWatch when password differs from what it was told last (call with pmu held).
func (b *Bus) reportLocked() {
	if b.pwWatch != nil && !b.looking && b.reported != b.password {
		b.reported = b.password
		b.pwWatch(b.password)
	}
}

// BeginLook holds back the reports of WatchPassword until EndLook, while the engine is selected only to see the field.
func (b *Bus) BeginLook() {
	b.pmu.Lock()
	defer b.pmu.Unlock()
	b.looking = true
}

// EndLook ends BeginLook and reports the state if it changed. A password field that was only seen while looking is not
// reported if another engine was selected again before.
func (b *Bus) EndLook() {
	b.pmu.Lock()
	b.looking = false
	b.pmu.Unlock()
	b.updatePassword()
}

// WatchField sets fn to be called whenever a text field gets the focus or none has it any more, and at once if one has it
// (nil stops). It is told nothing about the field.
func (b *Bus) WatchField(fn func(bool)) {
	b.pmu.Lock()
	b.fieldWatch, b.fieldTold = fn, false
	b.pmu.Unlock()
	b.updateField()
}

func (b *Bus) updateField() {
	b.pmu.Lock() // lock order: pmu, mu
	defer b.pmu.Unlock()
	b.mu.Lock()
	on := b.focusedLocked() != nil
	b.mu.Unlock()
	if b.fieldWatch != nil && !b.looking && b.fieldTold != on {
		b.fieldTold = on
		b.fieldWatch(on)
	}
}

// updatePassword recomputes Password after a focus or content type change and reports a change. The same changes are
// those of the focus (WatchField).
func (b *Bus) updatePassword() {
	b.recomputePassword(false)
	b.updateField()
}

// recomputePassword is updatePassword; held: passwordHold has passed.
func (b *Bus) recomputePassword(held bool) {
	b.pmu.Lock() // lock order: pmu, mu, Engine.mu
	defer b.pmu.Unlock()
	b.mu.Lock()
	e := b.focusedLocked()
	b.mu.Unlock()
	p := e != nil && e.isPassword()
	if b.password && !p && !held && passwordHold > 0 {
		if b.pwHold == nil {
			b.pwHold = time.AfterFunc(passwordHold, func() { b.recomputePassword(true) })
		}
		return
	}
	if b.pwHold != nil {
		b.pwHold.Stop()
		b.pwHold = nil
	}
	b.password = p
	b.reportLocked()
}

// Connect connects to the IBus private bus and registers the component and the engine.
// onGlobalEngineChanged is called with the new engine name every time the global engine changes (may be nil).
func Connect(addr string, onGlobalEngineChanged func(string)) (*Bus, error) {
	return ConnectAs(addr, ComponentName, EngineName, onGlobalEngineChanged)
}

// ConnectAs is like Connect but takes the component and engine names (for tests with an isolated ibus-daemon).
func ConnectAs(addr, compName, engName string, onGlobalEngineChanged func(string)) (*Bus, error) {
	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to IBus: %w", err)
	}
	ok := false
	limit := time.AfterFunc(connectWait, func() { conn.Close() }) // ends the calls below
	defer func() {
		if !limit.Stop() || !ok {
			conn.Close()
		}
	}()
	if err := conn.Auth(nil); err != nil {
		return nil, fmt.Errorf("IBus authentication failed: %w", err)
	}
	if err := conn.Hello(); err != nil {
		return nil, fmt.Errorf("IBus Hello failed: %w", err)
	}
	b := &Bus{conn: conn, addr: addr, engine: engName, engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1), changed: onGlobalEngineChanged}
	if err := conn.Export(factory{b}, factoryPath, factoryIface); err != nil {
		return nil, err
	}
	if err := conn.AddMatchSignal(dbus.WithMatchInterface(ibusIface), dbus.WithMatchMember("GlobalEngineChanged")); err != nil {
		return nil, fmt.Errorf("cannot subscribe to GlobalEngineChanged: %w", err)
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
		return nil, fmt.Errorf("cannot register the engine with IBus: %w", c.Err)
	}
	ok = true
	return b, nil
}

// Dial only connects to the IBus private bus and does not register a component (for reading and writing the global
// engine). Closing the registering connection sometimes unset the global engine on the desktop ibus-daemon (measured
// 2026-12-15). This connection is used to check and set it again, and to restore it at startup.
func Dial(addr string) (*Bus, error) {
	conn, err := dbus.Dial(addr)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to IBus: %w", err)
	}
	limit := time.AfterFunc(connectWait, func() { conn.Close() })
	defer limit.Stop()
	if err := conn.Auth(nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("IBus authentication failed: %w", err)
	}
	if err := conn.Hello(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("IBus Hello failed: %w", err)
	}
	return &Bus{conn: conn, addr: addr, engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}, nil
}

// Close closes the connection (ibus-daemon discards the registered component and engines).
func (b *Bus) Close() error { return b.conn.Close() }

// Alive reports whether the connection is still up (it drops when ibus-daemon restarts, for example).
func (b *Bus) Alive() bool { return b.conn.Connected() }

// How long to wait for ibus-daemon. The input waits meanwhile, also the release of what is held down. Other engines than
// ours may have to be started first.
var (
	connectWait     = 10 * time.Second
	callWait        = 2 * time.Second
	otherEngineWait = 20 * time.Second
)

// call calls a method of ibus-daemon. The error is context.DeadlineExceeded if there is no answer within d.
func (b *Bus) call(d time.Duration, method string, args ...any) *dbus.Call {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return b.conn.Object(ibusName, ibusPath).CallWithContext(ctx, method, 0, args...)
}

// GlobalEngine returns the name of the current global engine ("" if none).
func (b *Bus) GlobalEngine() (string, error) {
	var v dbus.Variant
	if err := b.call(callWait, propsIface+".Get", ibusIface, "GlobalEngine").Store(&v); err != nil {
		// It is an error when no engine is set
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

// SetGlobalEngine switches the global engine.
func (b *Bus) SetGlobalEngine(name string) error {
	d := callWait
	if name != EngineName {
		d = otherEngineWait
	}
	return retryCancelled(func() error { return b.call(d, ibusIface+".SetGlobalEngine", name).Err })
}

// cancelledWait is how long retryCancelled waits before it asks again.
var cancelledWait = 50 * time.Millisecond

// retryCancelled asks again when ibus-daemon cancelled a switch. It does that when another one comes in meanwhile, for
// example when GNOME Shell follows a window that gets the focus (measured 2026-12-27: about 1 of 60 starts).
func retryCancelled(set func() error) error {
	err := set()
	for i := 0; i < 4 && err != nil && strings.Contains(err.Error(), "cancelled"); i++ {
		time.Sleep(cancelledWait)
		err = set()
	}
	return err
}

// purposeWait is how long WaitFocus waits for the purpose of the field once the engine has the focus. ibus-daemon sends
// it to every new engine right after the focus.
const purposeWait = 100 * time.Millisecond

// WaitFocus waits up to d for the y2-remote-commit engine to get focus, and then for the purpose of the field, so that
// Password is right (and was reported) when it returns.
func (b *Bus) WaitFocus(d time.Duration) bool {
	deadline := time.After(d)
	var purpose <-chan time.Time
	for {
		b.mu.Lock()
		e := b.focusedLocked()
		b.mu.Unlock()
		if e != nil {
			if e.purposeKnown() {
				b.updatePassword()
				return true
			}
			if purpose == nil {
				purpose = time.After(purposeWait)
			}
		}
		select {
		case <-b.focusCh:
		case <-purpose:
			if e != nil {
				return true
			}
			purpose = nil
		case <-deadline:
			return e != nil
		}
	}
}

// Commit delivers committed text with CommitText from the focused engine (or, if none, the engine created last).
func (b *Bus) Commit(text string) error {
	b.mu.Lock()
	e := b.focusedLocked()
	if e == nil {
		e = b.latest
	}
	b.mu.Unlock()
	if e == nil {
		return ErrNoFocus
	}
	return b.conn.Emit(e.path, engineIface+".CommitText", NewText(text))
}

// Focused reports whether there is a focused engine.
func (b *Bus) Focused() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.focusedLocked() != nil
}

// focusedLocked returns the engine that has the focus, or nil.
func (b *Bus) focusedLocked() *Engine {
	if b.lastIn == nil || b.lastIn.outAt != 0 && newer(b.lastIn.outAt, b.inAt) {
		return nil
	}
	return b.lastIn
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
	if err := b.conn.Export(engineProps{e}, e.path, propsIface); err != nil {
		return "", err
	}
	return e.path, nil
}

func (b *Bus) destroyEngine(e *Engine) {
	b.mu.Lock()
	delete(b.engines, e.path)
	if b.lastIn == e {
		b.lastIn = nil
	}
	if b.latest == e {
		b.latest = nil
	}
	b.mu.Unlock()
	b.updatePassword()
	for _, iface := range []string{engineIface, serviceIface, propsIface} {
		_ = b.conn.Export(nil, e.path, iface)
	}
}

// engineFocus handles FocusIn (f) and FocusOut of e, whose call had this serial.
func (b *Bus) engineFocus(e *Engine, serial uint32, f bool) {
	b.mu.Lock()
	if f {
		if b.engines[e.path] == e && newer(serial, b.inAt) { // not destroyed meanwhile
			b.lastIn, b.inAt = e, serial
		}
	} else if newer(serial, e.outAt) {
		e.outAt = serial
	}
	b.mu.Unlock()
	b.updatePassword()
	if f {
		b.wake()
	}
}

// wake makes WaitFocus look again.
func (b *Bus) wake() {
	select {
	case b.focusCh <- struct{}{}:
	default:
	}
}
