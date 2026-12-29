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

	sdName    = "org.freedesktop.systemd1"
	sdPath    = "/org/freedesktop/systemd1"
	sdManager = "org.freedesktop.systemd1.Manager"
	sdUnit    = "org.freedesktop.systemd1.Unit"
	sdJob     = "org.freedesktop.systemd1.Job"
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
	v, err := display(ctx, "Seat")
	if err != nil {
		return false, err
	}
	return seatOf(v)
}

// Locked reports whether the desktop is locked, from the LockedHint that GNOME sets. The screen saver's GetActive is
// also true while the screen is only dark, and then a key opens the desktop.
func (Desk) Locked(ctx context.Context) (bool, error) {
	v, err := display(ctx, "LockedHint")
	if err != nil {
		return false, err
	}
	locked, ok := v.(bool)
	if !ok {
		return false, errors.New("unexpected answer from logind about the lock")
	}
	return locked, nil
}

// Restarting reports whether systemd is ending this process in order to start it again (and not to stop it).
func (Desk) Restarting(ctx context.Context) (bool, error) {
	c, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return false, err
	}
	defer c.Close()
	var unit dbus.ObjectPath
	if err := c.Object(sdName, sdPath).CallWithContext(ctx, sdManager+".GetUnitByPID", dbus.FlagNoAutoStart, uint32(os.Getpid())).Store(&unit); err != nil {
		return false, err
	}
	get := func(p dbus.ObjectPath, iface, name string) (any, error) {
		var v dbus.Variant
		err := c.Object(sdName, p).CallWithContext(ctx, propIface+".Get", dbus.FlagNoAutoStart, iface, name).Store(&v)
		return v.Value(), err
	}
	v, err := get(unit, sdUnit, "Job")
	if err != nil {
		return false, err
	}
	job, ok := jobOf(v)
	if !ok {
		return false, nil
	}
	kind, err := get(job, sdJob, "JobType")
	return kind == "restart", err
}

// jobOf reads the Job property of a unit: (0, "/") without a job.
func jobOf(v any) (dbus.ObjectPath, bool) {
	s, _ := v.([]any)
	if len(s) != 2 {
		return "", false
	}
	id, _ := s[0].(uint32)
	p, _ := s[1].(dbus.ObjectPath)
	return p, id != 0 && p.IsValid()
}

// display reads a property of the logind session of this user's desktop.
func display(ctx context.Context, property string) (any, error) {
	c, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	var user dbus.ObjectPath
	if err := c.Object(ldName, ldPath).CallWithContext(ctx, ldManager+".GetUser", 0, uint32(os.Getuid())).Store(&user); err != nil {
		return nil, err
	}
	get := func(p dbus.ObjectPath, iface, name string) (any, error) {
		var v dbus.Variant
		err := c.Object(ldName, p).CallWithContext(ctx, propIface+".Get", 0, iface, name).Store(&v)
		return v.Value(), err
	}
	v, err := get(user, ldUser, "Display")
	if err != nil {
		return nil, err
	}
	session, ok := objectOf(v)
	if !ok {
		return nil, errors.New("logind knows no desktop of this user")
	}
	if !graphical(ctx, c, session) {
		return nil, errors.New("the session that logind has as the desktop is not a graphical one")
	}
	return get(session, ldSession, property)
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
