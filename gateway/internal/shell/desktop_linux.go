package shell

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
)

// lstat is replaced by a test, which cannot make files of other users.
var lstat = syscall.Lstat

// loginSession is what counts of a session of logind.
type loginSession struct {
	uid    uint32
	typ    string // wayland, x11, tty, ...
	locked bool   // LockedHint
}

func (s loginSession) graphical() bool { return s.typ == "wayland" || s.typ == "x11" || s.typ == "mir" }

// saver is what the screen saver of the desktop says.
type saver int

const (
	saverAbsent  saver = iota // no such service (no desktop, or one that does not tell)
	saverUnknown              // it does not answer
	saverOff
	saverOn
)

// lockState puts together what logind and the screen saver say.
func lockState(uid uint32, all []loginSession, sv saver) LockState {
	mine, others, locked := false, false, sv == saverOn
	for _, s := range all {
		switch {
		case !s.graphical():
		case s.uid == uid:
			mine = true
			locked = locked || s.locked
		default:
			others = true
		}
	}
	switch {
	case locked:
		return LockOn
	case sv == saverOff:
		return LockOff
	case sv == saverUnknown, mine:
		// A desktop where nobody answers may be locked by a program that does not tell logind (swaylock, i3lock)
		return LockUnknown
	case others:
		// The login screen, or somebody else: the machine has a desktop, and the owner is not logged in to it
		return LockOn
	}
	return LockNoDesktop
}

// Desktop looks at the owner's desktop: whether it is locked, and for showing that a terminal is open.
type Desktop struct {
	// Closed is called when the owner presses the button to close the terminals.
	Closed func()

	mu   sync.Mutex
	sys  *dbus.Conn
	sess *dbus.Conn
	id   uint32 // the notification that is shown

	listening *dbus.Conn // the connection on which the button is waited for

	text func(open int) (summary, body, button string)
}

// NewDesktop returns a Desktop whose notification has the given text.
func NewDesktop(text func(open int) (summary, body, button string)) *Desktop {
	return &Desktop{text: text}
}

const (
	ldName = "org.freedesktop.login1"
	noName = "org.freedesktop.Notifications"
)

// savers are the services that tell whether the screen is locked. The first one that is there counts: GNOME also has
// the second name, but does not answer this question there; KDE has only the second.
var savers = []struct{ name, path string }{
	{"org.gnome.ScreenSaver", "/org/gnome/ScreenSaver"},
	{"org.freedesktop.ScreenSaver", "/org/freedesktop/ScreenSaver"},
}

func (d *Desktop) system() (*dbus.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sys == nil || !d.sys.Connected() {
		c, err := dbus.ConnectSystemBus()
		if err != nil {
			return nil, err
		}
		d.sys = c
	}
	return d.sys, nil
}

func (d *Desktop) session() (*dbus.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess == nil || !d.sess.Connected() {
		c, err := dbus.ConnectSessionBus()
		if err != nil {
			return nil, err
		}
		d.sess = c
		d.id = 0
	}
	return d.sess, nil
}

// Lock reads the lock state now.
func (d *Desktop) Lock(ctx context.Context) LockState {
	c, err := d.system()
	if err != nil {
		return LockUnknown
	}
	all, err := loginSessions(ctx, c)
	if err != nil {
		return LockUnknown
	}
	st := lockState(uint32(os.Getuid()), all, d.saver(ctx))
	if st == LockNoDesktop && displayServer(ctx, "/tmp/.X11-unix/X*", filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "wayland-*")) {
		return LockUnknown
	}
	return st
}

// displayServer reports whether a display server listens on one of these sockets. For logind, a desktop that was
// started from a text console (startx, or a compositor with seatd) is a session of the type tty, like a login on a
// server. Sockets of other users do not count: anybody can put one in /tmp/.X11-unix. (An X server may run as root.)
func displayServer(ctx context.Context, patterns ...string) bool {
	for _, p := range patterns {
		found, _ := filepath.Glob(p)
		for _, f := range found {
			var st syscall.Stat_t
			if err := lstat(f, &st); err == nil && st.Uid != 0 && st.Uid != uint32(os.Getuid()) {
				continue
			}
			var dial net.Dialer
			c, err := dial.DialContext(ctx, "unix", f)
			if err == nil {
				_ = c.Close()
				return true
			}
			// Nobody listens: left over from a server that crashed, or not a socket (wayland-0.lock)
			if !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, os.ErrNotExist) {
				return true
			}
		}
	}
	return false
}

func loginSessions(ctx context.Context, c *dbus.Conn) ([]loginSession, error) {
	var list []struct {
		ID   string
		UID  uint32
		User string
		Seat string
		Path dbus.ObjectPath
	}
	if err := c.Object(ldName, "/org/freedesktop/login1").CallWithContext(ctx, ldName+".Manager.ListSessions", 0).Store(&list); err != nil {
		return nil, err
	}
	var out []loginSession
	for _, l := range list {
		var p map[string]dbus.Variant
		if err := c.Object(ldName, l.Path).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", 0, ldName+".Session").Store(&p); err != nil {
			if e, ok := err.(dbus.Error); ok && e.Name == "org.freedesktop.DBus.Error.UnknownObject" {
				continue // it ended just now
			}
			return nil, err
		}
		s := loginSession{uid: l.UID}
		s.typ, _ = p["Type"].Value().(string)
		var known bool
		if s.locked, known = p["LockedHint"].Value().(bool); !known {
			s.locked = true
		}
		if st, _ := p["State"].Value().(string); st == "closing" {
			continue // logged out; something of it still runs
		}
		out = append(out, s)
	}
	return out, nil
}

func (d *Desktop) saver(ctx context.Context) saver {
	c, err := d.session()
	if err != nil {
		return saverAbsent // no session bus, no desktop; logind decides
	}
	for _, v := range savers {
		var has, on bool
		if err := c.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, v.name).Store(&has); err != nil {
			return saverUnknown
		}
		if !has {
			continue
		}
		if err := c.Object(v.name, dbus.ObjectPath(v.path)).CallWithContext(ctx, v.name+".GetActive", dbus.FlagNoAutoStart).Store(&on); err != nil {
			return saverUnknown
		}
		if on {
			return saverOn
		}
		return saverOff
	}
	return saverAbsent
}

// Show shows a notification while terminals are open, and takes it away afterwards. It returns at once.
func (d *Desktop) Show(open int) {
	select {
	case showQueue <- showing{d, open}:
	default: // the desktop does not answer
	}
}

type showing struct {
	d    *Desktop
	open int
}

var showQueue = func() chan showing {
	q := make(chan showing, 64)
	go func() {
		for s := range q {
			s.d.show(s.open)
		}
	}()
	return q
}()

func (d *Desktop) show(open int) {
	c, err := d.session()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o := c.Object(noName, "/org/freedesktop/Notifications")
	d.mu.Lock()
	id := d.id
	d.mu.Unlock()
	if open == 0 {
		if id != 0 {
			_ = o.CallWithContext(ctx, noName+".CloseNotification", dbus.FlagNoAutoStart, id).Err
		}
		d.setID(0)
		return
	}
	if id == 0 {
		d.listen(c)
	}
	sum, body, button := d.text(open)
	// "resident": it stays when its button was pressed. Critical ones are not folded away by themselves
	hints := map[string]dbus.Variant{"urgency": dbus.MakeVariant(byte(2)), "resident": dbus.MakeVariant(true)}
	if err := o.CallWithContext(ctx, noName+".Notify", dbus.FlagNoAutoStart, "y2-remote", id, "utilities-terminal", sum, body,
		[]string{"close", button}, hints, int32(0)).Store(&id); err == nil {
		d.setID(id)
	}
}

func (d *Desktop) setID(id uint32) {
	d.mu.Lock()
	d.id = id
	d.mu.Unlock()
}

// listen waits for the button of the notification, once for each connection to the bus.
func (d *Desktop) listen(c *dbus.Conn) {
	d.mu.Lock()
	again := d.listening == c
	d.listening = c
	d.mu.Unlock()
	if again {
		return
	}
	if err := c.AddMatchSignal(dbus.WithMatchSender(noName), dbus.WithMatchInterface(noName), dbus.WithMatchMember("ActionInvoked")); err != nil {
		return
	}
	ch := make(chan *dbus.Signal, 16)
	c.Signal(ch)
	go func() {
		for s := range ch {
			if len(s.Body) != 2 || s.Name != noName+".ActionInvoked" {
				continue
			}
			id, _ := s.Body[0].(uint32)
			d.mu.Lock()
			ours := id != 0 && id == d.id
			d.mu.Unlock()
			if ours && s.Body[1] == "close" && d.Closed != nil {
				d.Closed()
			}
		}
	}()
}
