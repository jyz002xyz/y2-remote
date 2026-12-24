package scene

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/dbusutil"
)

// D-Bus names used to read the lock state.
const (
	ssName  = "org.gnome.ScreenSaver"
	ssPath  = "/org/gnome/ScreenSaver"
	ssIface = "org.gnome.ScreenSaver"

	ldName    = "org.freedesktop.login1"
	ldPath    = "/org/freedesktop/login1"
	ldManager = "org.freedesktop.login1.Manager"
	ldSession = "org.freedesktop.login1.Session"
	propIface = "org.freedesktop.DBus.Properties"
)

// part is the state reported by one source.
type part struct{ known, locked bool }

// Combine combines the GNOME screen saver and the logind session: locked if either says so; unknown if neither can
// be read.
func Combine(ss, ld part) Lock {
	switch {
	case (ss.known && ss.locked) || (ld.known && ld.locked):
		return Locked
	case ss.known || ld.known:
		return Unlocked
	}
	return LockUnknown
}

// DBusLock reads the lock state from org.gnome.ScreenSaver (session bus: GetActive, signal ActiveChanged) and from
// the logind session's LockedHint (system bus: the session of this process from GetSessionByPID, or $XDG_SESSION_ID
// with GetSession; signal PropertiesChanged on the session object). A source that cannot be reached is "not known".
type DBusLock struct {
	sess    *dbus.Conn
	sys     *dbus.Conn
	session dbus.ObjectPath // logind session object ("" if not found)

	mu     sync.Mutex
	ss, ld part
	fn     func(Lock)
	last   Lock
	gen    uint64 // counts the changes reported by signals
}

// OpenDBusLock connects to the session and system buses and subscribes to the signals. It never fails: sources that
// cannot be reached stay unknown.
func OpenDBusLock() *DBusLock {
	d := &DBusLock{}
	if c, err := dbus.ConnectSessionBus(); err == nil {
		d.sess = c
		_ = c.AddMatchSignal(dbus.WithMatchSender(ssName), dbus.WithMatchObjectPath(ssPath), dbus.WithMatchInterface(ssIface),
			dbus.WithMatchMember("ActiveChanged"))
		ch := make(chan *dbus.Signal, 16)
		c.Signal(ch)
		go d.loop(ch, dbusutil.NewOwner(c, ssName))
	}
	if c, err := dbus.ConnectSystemBus(); err == nil {
		d.sys = c
		d.session = findSession(c)
		if d.session != "" {
			_ = c.AddMatchSignal(dbus.WithMatchSender(ldName), dbus.WithMatchObjectPath(d.session), dbus.WithMatchInterface(propIface),
				dbus.WithMatchMember("PropertiesChanged"))
			ch := make(chan *dbus.Signal, 16)
			c.Signal(ch)
			go d.loop(ch, dbusutil.NewOwner(c, ldName))
		}
	}
	return d
}

// findSession returns the logind session of this process: GetSessionByPID, then $XDG_SESSION_ID.
// (A helper started as a systemd user service is not in a session; then only the screen saver is used.)
func findSession(c *dbus.Conn) dbus.ObjectPath {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	m := c.Object(ldName, ldPath)
	var p dbus.ObjectPath
	if err := m.CallWithContext(ctx, ldManager+".GetSessionByPID", 0, uint32(os.Getpid())).Store(&p); err == nil &&
		graphical(ctx, c, p) {
		return p
	}
	if id := os.Getenv("XDG_SESSION_ID"); id != "" {
		if err := m.CallWithContext(ctx, ldManager+".GetSession", 0, id).Store(&p); err == nil && graphical(ctx, c, p) {
			return p
		}
	}
	return ""
}

// graphical reports whether the logind session is a graphical one (Type wayland or x11). A helper started from an
// SSH shell is in a tty session, whose LockedHint says nothing about the desktop.
func graphical(ctx context.Context, c *dbus.Conn, p dbus.ObjectPath) bool {
	var v dbus.Variant
	if err := c.Object(ldName, p).CallWithContext(ctx, propIface+".Get", 0, ldSession, "Type").Store(&v); err != nil {
		return false
	}
	return GraphicalType(v.Value())
}

// GraphicalType reports whether a logind session Type value is a graphical session.
func GraphicalType(v any) bool {
	s, _ := v.(string)
	return s == "wayland" || s == "x11"
}

// SessionPath returns the logind session object used ("" if none), for the startup log.
func (d *DBusLock) SessionPath() string { return string(d.session) }

func (d *DBusLock) readSS(ctx context.Context) part {
	if d.sess == nil {
		return part{}
	}
	var active bool
	if err := d.sess.Object(ssName, ssPath).CallWithContext(ctx, ssIface+".GetActive", 0).Store(&active); err != nil {
		return part{}
	}
	return part{known: true, locked: active}
}

func (d *DBusLock) readLD(ctx context.Context) part {
	if d.sys == nil || d.session == "" {
		return part{}
	}
	var v dbus.Variant
	if err := d.sys.Object(ldName, d.session).CallWithContext(ctx, propIface+".Get", 0, ldSession, "LockedHint").Store(&v); err != nil {
		return part{}
	}
	b, ok := v.Value().(bool)
	return part{known: ok, locked: b}
}

// Read reads both sources now. A signal that arrives meanwhile is newer than what was read and wins; a source that
// cannot be read keeps its last known state.
func (d *DBusLock) Read(ctx context.Context) Lock {
	d.mu.Lock()
	gen := d.gen
	d.mu.Unlock()
	var wg sync.WaitGroup
	var ss, ld part
	wg.Add(2)
	go func() { defer wg.Done(); ss = d.readSS(ctx) }()
	go func() { defer wg.Done(); ld = d.readLD(ctx) }()
	wg.Wait()
	return d.merge(gen, ss, ld)
}

// merge takes over what Read read, unless a signal arrived since gen.
func (d *DBusLock) merge(gen uint64, ss, ld part) Lock {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.gen == gen {
		if ss.known {
			d.ss = ss
		}
		if ld.known {
			d.ld = ld
		}
	}
	d.last = Combine(d.ss, d.ld)
	return d.last
}

// Watch sets the function called with every change, and calls it with the current state (which may have changed since
// the last Read).
func (d *DBusLock) Watch(fn func(Lock)) {
	d.mu.Lock()
	d.fn = fn
	l := d.last
	d.mu.Unlock()
	if fn != nil {
		fn(l)
	}
}

// loop handles the signals of one connection. Only signals of the service that owns the state count: on the system bus
// every user of the machine can send signals.
func (d *DBusLock) loop(ch chan *dbus.Signal, from interface{ Sent(sender string) bool }) {
	for s := range ch {
		if !from.Sent(s.Sender) {
			continue
		}
		switch {
		case s.Name == ssIface+".ActiveChanged" && len(s.Body) == 1:
			active, ok := s.Body[0].(bool)
			if !ok {
				continue
			}
			d.set(func() { d.ss = part{known: true, locked: active} })
		case s.Name == propIface+".PropertiesChanged" && s.Path == d.session && len(s.Body) >= 2:
			if iface, _ := s.Body[0].(string); iface != ldSession {
				continue
			}
			changed, _ := s.Body[1].(map[string]dbus.Variant)
			if v, ok := changed["LockedHint"]; ok {
				if b, ok := v.Value().(bool); ok {
					d.set(func() { d.ld = part{known: true, locked: b} })
				}
			} else if len(s.Body) >= 3 {
				if inv, _ := s.Body[2].([]string); containsString(inv, "LockedHint") {
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					p := d.readLD(ctx)
					cancel()
					d.set(func() { d.ld = p })
				}
			}
		}
	}
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// set applies a change and reports the combined state if it changed.
func (d *DBusLock) set(change func()) {
	d.mu.Lock()
	d.gen++
	change()
	l := Combine(d.ss, d.ld)
	fn := d.fn
	changed := l != d.last
	d.last = l
	d.mu.Unlock()
	if changed && fn != nil {
		fn(l)
	}
}

// Close closes the connections.
func (d *DBusLock) Close() {
	if d.sess != nil {
		d.sess.Close()
	}
	if d.sys != nil {
		d.sys.Close()
	}
}
