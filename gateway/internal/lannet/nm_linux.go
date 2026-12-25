package lannet

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

const (
	nmName    = "org.freedesktop.NetworkManager"
	nmPath    = dbus.ObjectPath("/org/freedesktop/NetworkManager")
	nmActive  = nmName + ".Connection.Active"
	nmDevice  = nmName + ".Device"
	nmTimeout = 2 * time.Second // for one lookup as a whole

	nmConnActivated   = 2   // NM_ACTIVE_CONNECTION_STATE_ACTIVATED
	nmDeviceActivated = 100 // NM_DEVICE_STATE_ACTIVATED
	nmDeviceEthernet  = 1
	nmDeviceWifi      = 2

	typeWifi     = "802-11-wireless"
	typeEthernet = "802-3-ethernet"
)

// nmUser is the user NetworkManager must run as; tests change it.
var nmUser uint32

// connectBus opens a connection of our own to the system bus; tests change it.
var connectBus = func() (*dbus.Conn, error) { return dbus.ConnectSystemBus() }

// nmClient asks NetworkManager about connections. It is used by one goroutine at a time.
type nmClient struct {
	conn *dbus.Conn
	busy chan struct{} // holds a token while a lookup runs, which may be longer than its caller waits
}

func newNMClient() *nmClient { return &nmClient{busy: make(chan struct{}, 1)} }

// do runs f with a connection to NetworkManager, for at most nmTimeout. Any failure other than a vpnnet.Reason
// is ReasonNoManager and drops the connection.
func (c *nmClient) do(f func(context.Context, *nmBus) error) error {
	select {
	case c.busy <- struct{}{}:
	default: // the last lookup still hangs
		return ReasonNoManager
	}
	ctx, cancel := context.WithTimeout(context.Background(), nmTimeout)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		b, err := c.bus(ctx)
		if err == nil {
			err = f(ctx, b)
		}
		var r vpnnet.Reason
		if err != nil && !errors.As(err, &r) {
			if c.conn != nil {
				_ = c.conn.Close()
				c.conn = nil
			}
			err = ReasonNoManager
		}
		<-c.busy // before the caller can ask again
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Both may be ready
		select {
		case err := <-done:
			return err
		default:
			return ReasonNoManager
		}
	}
}

// bus returns the connection, and NetworkManager's address on it after checking who that is.
func (c *nmClient) bus(ctx context.Context) (*nmBus, error) {
	if c.conn == nil || !c.conn.Connected() {
		conn, err := connectBus()
		if err != nil {
			return nil, err
		}
		c.conn = conn
	}
	b := &nmBus{conn: c.conn}
	d := c.conn.BusObject()
	// By its unique name, a restart in the middle of a lookup makes the lookup fail
	if err := d.CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, nmName).Store(&b.owner); err != nil {
		return nil, err
	}
	var uid uint32
	if err := d.CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionUnixUser", 0, b.owner).Store(&uid); err != nil {
		return nil, err
	}
	if uid != nmUser {
		return nil, fmt.Errorf("NetworkManager runs as user %d", uid)
	}
	return b, nil
}

type nmBus struct {
	conn  *dbus.Conn
	owner string
}

type props map[string]dbus.Variant

func (b *nmBus) all(ctx context.Context, p dbus.ObjectPath, iface string) (props, error) {
	var m props
	err := b.conn.Object(b.owner, p).CallWithContext(ctx, "org.freedesktop.DBus.Properties.GetAll", dbus.FlagNoAutoStart, iface).Store(&m)
	return m, err
}

// get returns a property of the expected type.
func get[T any](p props, k string) (T, error) {
	v, ok := p[k].Value().(T)
	if !ok {
		return v, fmt.Errorf("property %s: unexpected type", k)
	}
	return v, nil
}

// gone tells whether the object asked about is no longer there.
func gone(err error) bool {
	var e dbus.Error
	return errors.As(err, &e) && (e.Name == "org.freedesktop.DBus.Error.UnknownObject" || e.Name == "org.freedesktop.DBus.Error.UnknownMethod")
}

// activeConns returns the active connections, by path. One that ends meanwhile is left out.
func (b *nmBus) activeConns(ctx context.Context) (map[dbus.ObjectPath]props, error) {
	root, err := b.all(ctx, nmPath, nmName)
	if err != nil {
		return nil, err
	}
	paths, err := get[[]dbus.ObjectPath](root, "ActiveConnections")
	if err != nil {
		return nil, err
	}
	out := map[dbus.ObjectPath]props{}
	for _, p := range paths {
		m, err := b.all(ctx, p, nmActive)
		if gone(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[p] = m
	}
	return out, nil
}

// active returns the connection with the UUID if it is completely up.
func (c *nmClient) active(uuid string) (*connection, error) {
	var out *connection
	err := c.do(func(ctx context.Context, b *nmBus) error {
		all, err := b.activeConns(ctx)
		if err != nil {
			return err
		}
		var path dbus.ObjectPath
		for p, m := range all {
			u, err := get[string](m, "Uuid")
			if err != nil {
				return err
			}
			if !strings.EqualFold(u, uuid) {
				continue
			}
			if path != "" { // on two devices, or the old one is still going away
				return ReasonSeveral
			}
			path = p
		}
		if path == "" {
			return ReasonInactive
		}
		out, err = b.connection(ctx, path, all[path])
		return err
	})
	if err != nil {
		return nil, err // out may still be written to
	}
	return out, nil
}

// connection reads an active connection and its device.
func (b *nmBus) connection(ctx context.Context, path dbus.ObjectPath, ac props) (*connection, error) {
	if s, err := get[uint32](ac, "State"); err != nil {
		return nil, err
	} else if s != nmConnActivated {
		return nil, ReasonNotReady
	}
	typ, err := get[string](ac, "Type")
	if err != nil {
		return nil, err
	}
	uuid, err := get[string](ac, "Uuid")
	if err != nil {
		return nil, err
	}
	devs, err := get[[]dbus.ObjectPath](ac, "Devices")
	if err != nil {
		return nil, err
	}
	if (typ != typeWifi && typ != typeEthernet) || len(devs) != 1 {
		return nil, ReasonConnType
	}
	out := &connection{wifi: typ == typeWifi}
	dev := devs[0]
	if out.iface, err = b.device(ctx, dev, path, out.wifi); err != nil {
		return nil, err
	}

	// What the device was really set up with; the stored connection may have been edited since
	var applied map[string]map[string]dbus.Variant
	var version uint64
	if err := b.conn.Object(b.owner, dev).CallWithContext(ctx, nmDevice+".GetAppliedConnection", dbus.FlagNoAutoStart, uint32(0)).Store(&applied, &version); err != nil {
		if gone(err) {
			return nil, ReasonNotReady
		}
		return nil, err
	}
	if u, err := get[string](applied["connection"], "uuid"); err != nil || !strings.EqualFold(u, uuid) {
		return nil, ReasonNotReady
	}
	if out.wifi {
		out.password = hasPassword(applied)
	}

	for _, v := range []string{"Ip4Config", "Ip6Config"} {
		p, err := get[dbus.ObjectPath](ac, v)
		if err != nil {
			return nil, err
		}
		if p == "/" {
			continue
		}
		m, err := b.all(ctx, p, nmName+"."+strings.Replace(v, "Ip", "IP", 1))
		if gone(err) {
			return nil, ReasonNotReady
		}
		if err != nil {
			return nil, err
		}
		data, err := get[[]map[string]dbus.Variant](m, "AddressData")
		if err != nil {
			return nil, err
		}
		for _, d := range data {
			s, err := get[string](d, "address")
			if err != nil {
				return nil, err
			}
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, err
			}
			out.addrs = append(out.addrs, a)
		}
	}

	// The answers above came one after the other: make sure that they were about the same moment
	again, err := b.all(ctx, path, nmActive)
	if gone(err) {
		return nil, ReasonNotReady
	}
	if err != nil {
		return nil, err
	}
	if s, err := get[uint32](again, "State"); err != nil || s != nmConnActivated {
		return nil, ReasonNotReady
	}
	if i, err := b.device(ctx, dev, path, out.wifi); err != nil || i != out.iface {
		return nil, ReasonNotReady
	}
	return out, nil
}

// device checks that the device is up with the active connection ac, and returns its interface.
func (b *nmBus) device(ctx context.Context, dev, ac dbus.ObjectPath, wifi bool) (string, error) {
	m, err := b.all(ctx, dev, nmDevice)
	if gone(err) {
		return "", ReasonNotReady
	}
	if err != nil {
		return "", err
	}
	state, err1 := get[uint32](m, "State")
	kind, err2 := get[uint32](m, "DeviceType")
	cur, err3 := get[dbus.ObjectPath](m, "ActiveConnection")
	iface, err4 := get[string](m, "Interface")
	ip, err5 := get[string](m, "IpInterface")
	if err := errors.Join(err1, err2, err3, err4, err5); err != nil {
		return "", err
	}
	want := uint32(nmDeviceEthernet)
	if wifi {
		want = nmDeviceWifi
	}
	switch {
	case state != nmDeviceActivated || cur != ac:
		return "", ReasonNotReady
	case kind != want || iface != ip: // such as PPPoE over Ethernet
		return "", ReasonConnType
	}
	return iface, vpnnet.CheckName(iface)
}

// hasPassword tells whether the Wi-Fi settings only connect to a network that knows a shared password. Enterprise
// Wi-Fi is not accepted: whether the server is checked depends on more settings than are looked at here.
func hasPassword(s map[string]map[string]dbus.Variant) bool {
	if v, ok := s[typeWifi]["mode"]; ok && v.Value() != "infrastructure" {
		return false
	}
	km, _ := s[typeWifi+"-security"]["key-mgmt"].Value().(string)
	return km == "wpa-psk" || km == "sae"
}

// watchNM calls changed after every change that NetworkManager reports, until ctx is done or the connection to the bus
// is lost.
func watchNM(ctx context.Context, started, changed func()) error {
	conn, err := connectBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	add := func(o ...dbus.MatchOption) error {
		c, cancel := context.WithTimeout(ctx, nmTimeout)
		defer cancel()
		return conn.AddMatchSignalContext(c, o...)
	}
	for _, i := range []string{nmName, nmActive, nmDevice} {
		if err := add(dbus.WithMatchSender(nmName), dbus.WithMatchInterface("org.freedesktop.DBus.Properties"),
			dbus.WithMatchMember("PropertiesChanged"), dbus.WithMatchArg(0, i)); err != nil {
			return err
		}
	}
	if err := add(dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, nmName)); err != nil {
		return err
	}
	ch := make(chan *dbus.Signal, 64)
	conn.Signal(ch)
	started()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-ch: // who sent it does not matter: it only causes a check
			if !ok {
				return errors.New("the connection to the system bus was lost")
			}
			changed()
		}
	}
}
