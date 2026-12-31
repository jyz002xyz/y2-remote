package scene

import (
	"context"
	"errors"
	"os"

	"github.com/godbus/dbus/v5"
)

// Desk locks the GNOME session and tells what is needed to decide about it (-lock-after-use). It connects for every
// question: they are rare.
type Desk struct{}

const ldUser = "org.freedesktop.login1.User"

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

// ErrWhichDesktop is what Seated returns if this user has a desktop in front of the machine and a headless one.
var ErrWhichDesktop = errors.New("this user has a desktop in front of the machine and a headless one, and it is not certain which of them would be locked")

// Seated reports whether the desktop is the one in front of the machine (it has a seat; a headless session has none).
// GNOME does not share that one while it is locked, so that nobody can unlock it from a device.
//
// Lock goes to the session bus, which all desktops of a user share, and logind does not know the session of a GNOME
// Shell that the user's service manager started. So it is certain only if all desktops of the user are of the same kind.
func (Desk) Seated(ctx context.Context) (bool, error) {
	c, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return false, err
	}
	defer c.Close()
	user, err := userOf(ctx, c)
	if err != nil {
		return false, err
	}
	v, err := property(ctx, c, user, ldUser, "Sessions")
	if err != nil {
		return false, err
	}
	list, ok := v.([][]any)
	if !ok {
		return false, errors.New("unexpected answer from logind about the sessions")
	}
	var seats []bool
	for _, s := range list {
		p, ok := objectOf(s)
		if !ok {
			return false, errors.New("unexpected answer from logind about a session")
		}
		typ, err := property(ctx, c, p, ldSession, "Type")
		if err != nil {
			return false, err // it ended just now, perhaps: the caller asks again
		}
		if !GraphicalType(typ) {
			continue
		}
		state, err := property(ctx, c, p, ldSession, "State")
		if err != nil {
			return false, err
		}
		if state == "closing" {
			continue
		}
		seat, err := property(ctx, c, p, ldSession, "Seat")
		if err != nil {
			return false, err
		}
		seated, err := seatOf(seat)
		if err != nil {
			return false, err
		}
		seats = append(seats, seated)
	}
	return sameSeat(seats)
}

// sameSeat returns what all of seats say.
func sameSeat(seats []bool) (bool, error) {
	if len(seats) == 0 {
		return false, errors.New("logind knows no desktop of this user")
	}
	for _, s := range seats {
		if s != seats[0] {
			return false, ErrWhichDesktop
		}
	}
	return seats[0], nil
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

// display reads a property of the logind session of this user's desktop.
func display(ctx context.Context, name string) (any, error) {
	c, err := dbus.ConnectSystemBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	user, err := userOf(ctx, c)
	if err != nil {
		return nil, err
	}
	v, err := property(ctx, c, user, ldUser, "Display")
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
	return property(ctx, c, session, ldSession, name)
}

// userOf returns the logind object of this user.
func userOf(ctx context.Context, c *dbus.Conn) (p dbus.ObjectPath, err error) {
	err = c.Object(ldName, ldPath).CallWithContext(ctx, ldManager+".GetUser", 0, uint32(os.Getuid())).Store(&p)
	return p, err
}

// property reads a property of a logind object.
func property(ctx context.Context, c *dbus.Conn, p dbus.ObjectPath, iface, name string) (any, error) {
	var v dbus.Variant
	err := c.Object(ldName, p).CallWithContext(ctx, propIface+".Get", 0, iface, name).Store(&v)
	return v.Value(), err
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
