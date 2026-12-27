package scene

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

// Desk locks the GNOME session and tells what is needed to decide about it (-lock-after-use). It connects for every
// question: they are rare.
type Desk struct{}

const (
	ldUser = "org.freedesktop.login1.User"

	imName  = "org.gnome.Mutter.IdleMonitor"
	imPath  = "/org/gnome/Mutter/IdleMonitor/Core"
	imIface = "org.gnome.Mutter.IdleMonitor"
)

// Lock asks GNOME to lock the screen. GNOME answers before the lock screen is there, and also when locking is switched
// off (org.gnome.desktop.lockdown disable-lock-screen): read the state afterwards.
func (Desk) Lock(ctx context.Context) error {
	c, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Object(ssName, ssPath).CallWithContext(ctx, ssIface+".Lock", dbus.FlagNoAutoStart).Err
}

// Idle returns how long nobody used a keyboard or a pointer, here or from a device.
func (Desk) Idle(ctx context.Context) (time.Duration, error) {
	c, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return 0, err
	}
	defer c.Close()
	var ms uint64
	if err := c.Object(imName, imPath).CallWithContext(ctx, imIface+".GetIdletime", dbus.FlagNoAutoStart).Store(&ms); err != nil {
		return 0, err
	}
	return time.Duration(ms) * time.Millisecond, nil
}

// Seated reports whether the desktop is the one in front of the machine (it has a seat; a headless session has none).
// GNOME does not share that one while it is locked, so that nobody can unlock it from a device.
func (Desk) Seated(ctx context.Context) (bool, error) {
	c, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return false, err
	}
	defer c.Close()
	var user dbus.ObjectPath
	if err := c.Object(ldName, ldPath).CallWithContext(ctx, ldManager+".GetUser", 0, uint32(os.Getuid())).Store(&user); err != nil {
		return false, err
	}
	get := func(p dbus.ObjectPath, iface, name string) (any, error) {
		var v dbus.Variant
		err := c.Object(ldName, p).CallWithContext(ctx, propIface+".Get", 0, iface, name).Store(&v)
		return v.Value(), err
	}
	v, err := get(user, ldUser, "Display")
	if err != nil {
		return false, err
	}
	display, ok := objectOf(v)
	if !ok {
		return false, errors.New("logind knows no desktop of this user")
	}
	if !graphical(ctx, c, display) {
		return false, errors.New("the session that logind has as the desktop is not a graphical one")
	}
	if v, err = get(display, ldSession, "Seat"); err != nil {
		return false, err
	}
	return seatOf(v)
}

// objectOf reads a logind (name, object path) pair; false if it names nothing.
func objectOf(v any) (dbus.ObjectPath, bool) {
	s, _ := v.([]any)
	if len(s) != 2 {
		return "", false
	}
	name, _ := s[0].(string)
	p, _ := s[1].(dbus.ObjectPath)
	return p, name != "" && p.IsValid()
}

// seatOf reads the Seat property of a session: ("", "/") for one without a seat.
func seatOf(v any) (bool, error) {
	s, _ := v.([]any)
	if len(s) != 2 {
		return false, errors.New("unexpected answer from logind about the seat")
	}
	name, ok := s[0].(string)
	if !ok {
		return false, errors.New("unexpected answer from logind about the seat")
	}
	return name != "", nil
}
