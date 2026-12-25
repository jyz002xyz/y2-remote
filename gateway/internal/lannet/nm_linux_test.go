package lannet

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// testBus starts a bus of our own, and makes the package use it. The real system bus is never used.
func testBus(t *testing.T) func() *dbus.Conn {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir := t.TempDir()
	addr := "unix:path=" + filepath.Join(dir, "bus")
	conf := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(conf, []byte(`<busconfig><type>custom</type><listen>`+addr+`</listen><auth>EXTERNAL</auth>
<policy context="default"><allow send_destination="*" eavesdrop="true"/><allow own="*"/><allow receive_sender="*"/></policy></busconfig>`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := exec.Command(bin, "--nofork", "--config-file="+conf)
	d.Stderr = os.Stderr
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Process.Kill(); _ = d.Wait() })
	oldBus, oldUser := connectBus, nmUser
	t.Cleanup(func() { connectBus, nmUser = oldBus, oldUser })
	connectBus = func() (*dbus.Conn, error) { return dbus.Connect(addr) }
	nmUser = uint32(os.Getuid())
	return func() *dbus.Conn {
		for i := 0; ; i++ {
			c, err := dbus.Connect(addr)
			if err == nil {
				t.Cleanup(func() { _ = c.Close() })
				return c
			}
			if i > 200 {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// fakeNM is a NetworkManager with the objects of one or two connections.
type fakeNM struct {
	conn *dbus.Conn

	mu      sync.Mutex
	objects map[dbus.ObjectPath]map[string]props
	applied map[string]map[string]dbus.Variant
	delay   time.Duration
	asked   func(path dbus.ObjectPath, iface string) // called before each answer, with mu held
}

type fakeObject struct {
	f    *fakeNM
	path dbus.ObjectPath
}

var errGone = dbus.NewError("org.freedesktop.DBus.Error.UnknownMethod", []any{"Object does not exist"})

func (o fakeObject) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	o.f.mu.Lock()
	defer o.f.mu.Unlock()
	time.Sleep(o.f.delay)
	if o.f.asked != nil {
		o.f.asked(o.path, iface)
	}
	p, ok := o.f.objects[o.path][iface]
	if !ok {
		return nil, errGone
	}
	return maps.Clone(p), nil
}

func (o fakeObject) GetAppliedConnection(uint32) (map[string]map[string]dbus.Variant, uint64, *dbus.Error) {
	o.f.mu.Lock()
	defer o.f.mu.Unlock()
	return o.f.applied, 1, nil
}

const (
	acPath  = nmPath + "/ActiveConnection/1"
	ac2Path = nmPath + "/ActiveConnection/2"
	devPath = nmPath + "/Devices/3"
	ip4Path = nmPath + "/IP4Config/4"
)

func v(x any) dbus.Variant { return dbus.MakeVariant(x) }

func newFakeNM(t *testing.T, c *dbus.Conn, iface string) *fakeNM {
	t.Helper()
	f := &fakeNM{conn: c}
	f.reset(iface)
	for _, p := range []dbus.ObjectPath{nmPath, acPath, ac2Path, devPath, ip4Path, nmPath + "/ActiveConnection/gone"} {
		for _, i := range []string{"org.freedesktop.DBus.Properties", nmDevice} {
			if err := c.Export(fakeObject{f, p}, p, i); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.own(t)
	return f
}

func (f *fakeNM) own(t *testing.T) {
	t.Helper()
	if r, err := f.conn.RequestName(nmName, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
		t.Fatal(r, err)
	}
}

// reset makes the state that is accepted: a Wi-Fi connection with a password, completely up.
func (f *fakeNM) reset(iface string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delay, f.asked = 0, nil
	f.objects = map[dbus.ObjectPath]map[string]props{
		nmPath: {nmName: {"ActiveConnections": v([]dbus.ObjectPath{acPath, nmPath + "/ActiveConnection/gone"})}},
		acPath: {nmActive: {"Uuid": v(testUUID), "State": v(uint32(2)), "Type": v(typeWifi), "Devices": v([]dbus.ObjectPath{devPath}),
			"Ip4Config": v(ip4Path), "Ip6Config": v(dbus.ObjectPath("/"))}},
		devPath: {nmDevice: {"State": v(uint32(100)), "DeviceType": v(uint32(2)), "ActiveConnection": v(acPath),
			"Interface": v(iface), "IpInterface": v(iface)}},
		ip4Path: {nmName + ".IP4Config": {"AddressData": v([]map[string]dbus.Variant{{"address": v("192.168.1.7"), "prefix": v(uint32(24))}})}},
	}
	f.applied = map[string]map[string]dbus.Variant{
		"connection":           {"uuid": v(testUUID), "type": v(typeWifi)},
		typeWifi:               {"mode": v("infrastructure")},
		typeWifi + "-security": {"key-mgmt": v("wpa-psk")},
	}
}

func (f *fakeNM) set(p dbus.ObjectPath, iface, k string, x any) { f.objects[p][iface][k] = v(x) }

// wired turns the connection into an Ethernet one.
func (f *fakeNM) wired() {
	f.set(acPath, nmActive, "Type", typeEthernet)
	f.set(devPath, nmDevice, "DeviceType", uint32(1))
	f.applied = map[string]map[string]dbus.Variant{"connection": {"uuid": v(testUUID), "type": v(typeEthernet)}, typeEthernet: {}}
}

func TestNetworkManager(t *testing.T) {
	start := testBus(t)
	c := newNMClient()
	if _, err := c.active(testUUID); err != ReasonNoManager {
		t.Fatalf("nothing on the bus: %v", err)
	}
	f := newFakeNM(t, start(), "wlan7")
	ok := func(what string) {
		t.Helper()
		got, err := c.active(testUUID)
		if err != nil || got.iface != "wlan7" || !got.wifi || !got.password || len(got.addrs) != 1 || got.addrs[0].String() != "192.168.1.7" {
			t.Fatalf("%s: %+v %v", what, got, err)
		}
	}
	ok("at first")

	for name, x := range map[string]struct {
		change func()
		want   vpnnet.Reason
	}{
		"another connection":         {func() { f.set(acPath, nmActive, "Uuid", "ffffffff-1111-2222-3333-444455556666") }, ReasonInactive},
		"none":                       {func() { f.set(nmPath, nmName, "ActiveConnections", []dbus.ObjectPath{}) }, ReasonInactive},
		"activating":                 {func() { f.set(acPath, nmActive, "State", uint32(1)) }, ReasonNotReady},
		"deactivating":               {func() { f.set(acPath, nmActive, "State", uint32(3)) }, ReasonNotReady},
		"device getting its address": {func() { f.set(devPath, nmDevice, "State", uint32(70)) }, ReasonNotReady},
		"device already elsewhere":   {func() { f.set(devPath, nmDevice, "ActiveConnection", ac2Path) }, ReasonNotReady},
		"twice, one going away": {func() {
			f.set(nmPath, nmName, "ActiveConnections", []dbus.ObjectPath{acPath, ac2Path})
			m := maps.Clone(f.objects[acPath][nmActive])
			m["State"] = v(uint32(3))
			f.objects[ac2Path] = map[string]props{nmActive: m}
		}, ReasonSeveral},
		"two devices":     {func() { f.set(acPath, nmActive, "Devices", []dbus.ObjectPath{devPath, devPath}) }, ReasonConnType},
		"a bridge":        {func() { f.set(acPath, nmActive, "Type", "bridge") }, ReasonConnType},
		"device type":     {func() { f.set(devPath, nmDevice, "DeviceType", uint32(13)) }, ReasonConnType},
		"PPPoE":           {func() { f.set(devPath, nmDevice, "IpInterface", "ppp0") }, ReasonConnType},
		"applied another": {func() { f.applied["connection"]["uuid"] = v("ffffffff-1111-2222-3333-444455556666") }, ReasonNotReady},
		"a wrong type":    {func() { f.set(acPath, nmActive, "State", "2") }, ReasonNoManager},
		"missing":         {func() { delete(f.objects[acPath][nmActive], "Uuid") }, ReasonNoManager},
		"bad address": {func() {
			f.set(ip4Path, nmName+".IP4Config", "AddressData", []map[string]dbus.Variant{{"address": v("x")}})
		}, ReasonNoManager},
		// It changes between the answers
		"leaves meanwhile": {func() {
			f.asked = func(p dbus.ObjectPath, _ string) {
				if p == ip4Path {
					f.set(acPath, nmActive, "State", uint32(3))
				}
			}
		}, ReasonNotReady},
		"device leaves meanwhile": {func() {
			f.asked = func(p dbus.ObjectPath, _ string) {
				if p == ip4Path {
					f.set(devPath, nmDevice, "State", uint32(110))
				}
			}
		}, ReasonNotReady},
		"gone meanwhile": {func() {
			f.asked = func(p dbus.ObjectPath, _ string) {
				if p == ip4Path {
					delete(f.objects, acPath)
				}
			}
		}, ReasonNotReady},
	} {
		f.mu.Lock()
		x.change()
		f.mu.Unlock()
		if got, err := c.active(testUUID); err != x.want {
			t.Errorf("%s: %+v %v, want %v", name, got, err, x.want)
		}
		f.reset("wlan7")
		ok("after " + name)
	}

	// Slow: it does not wait, and recovers
	f.mu.Lock()
	f.delay = 1500 * time.Millisecond
	f.mu.Unlock()
	begin := time.Now()
	if _, err := c.active(testUUID); err != ReasonNoManager || time.Since(begin) > nmTimeout+time.Second {
		t.Errorf("slow: %v after %v", err, time.Since(begin))
	}
	f.reset("wlan7")
	for i := 0; ; i++ {
		if _, err := c.active(testUUID); err == nil {
			break
		}
		if i > 100 {
			t.Fatal("does not recover")
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Another user's program with the name
	nmUser++
	if _, err := c.active(testUUID); err != ReasonNoManager {
		t.Errorf("another user: %v", err)
	}
	nmUser--
	ok("the right user")

	// Stopped, then started again
	if _, err := f.conn.ReleaseName(nmName); err != nil {
		t.Fatal(err)
	}
	if _, err := c.active(testUUID); err != ReasonNoManager {
		t.Errorf("stopped: %v", err)
	}
	f.own(t)
	ok("started again")
}

func TestHasPassword(t *testing.T) {
	for _, c := range []struct {
		mode, km string
		want     bool
	}{
		{"infrastructure", "wpa-psk", true}, {"", "sae", true},
		{"infrastructure", "", false}, {"infrastructure", "none", false}, {"infrastructure", "owe", false},
		{"infrastructure", "wpa-eap", false}, {"infrastructure", "ieee8021x", false},
		{"ap", "wpa-psk", false}, {"adhoc", "wpa-psk", false}, {"mesh", "sae", false},
	} {
		s := map[string]map[string]dbus.Variant{typeWifi: {}}
		if c.mode != "" {
			s[typeWifi]["mode"] = v(c.mode)
		}
		if c.km != "" {
			s[typeWifi+"-security"] = map[string]dbus.Variant{"key-mgmt": v(c.km)}
		}
		if got := hasPassword(s); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// Changes are reported at once; without the bus, or without the kernel's reports, the network counts as not watched
func TestWatch(t *testing.T) {
	start := testBus(t)
	conn := start()
	f := newFakeNM(t, conn, "wlan7")
	n, err := Parse("192.168.1.0/24 nm:" + testUUID)
	if err != nil {
		t.Fatal(err)
	}
	var calls, good atomic.Int64
	var last, broken atomic.Bool
	var bus atomic.Pointer[dbus.Conn]
	connect := connectBus
	connectBus = func() (*dbus.Conn, error) {
		if broken.Load() {
			return nil, errors.New("no bus")
		}
		c, err := connect()
		bus.Store(c)
		return c, err
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.Watch(ctx, func(ok bool) {
			calls.Add(1)
			last.Store(ok)
			if ok {
				good.Add(1)
			}
		})
	}()
	until := func(what string, cond func() bool) {
		t.Helper()
		for i := 0; !cond(); i++ {
			if i > 500 {
				t.Fatal(what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	until("not watching", func() bool { return good.Load() > 0 })
	was := good.Load()
	if err := conn.Emit(acPath, "org.freedesktop.DBus.Properties.PropertiesChanged", nmActive, map[string]dbus.Variant{"State": v(uint32(3))}, []string{}); err != nil {
		t.Fatal(err)
	}
	until("the change was not reported", func() bool { return good.Load() > was })
	was = good.Load()
	if _, err := f.conn.ReleaseName(nmName); err != nil {
		t.Fatal(err)
	}
	until("the end of NetworkManager was not reported", func() bool { return good.Load() > was })
	broken.Store(true)
	_ = bus.Load().Close()
	until("the loss of the bus was not reported", func() bool { return !last.Load() })
	broken.Store(false)
	until("not watching again", last.Load)
	cancel()
	<-done
}

// The real system bus: read only, and only that it answers in the expected form (skipped without NetworkManager)
func TestRealNetworkManager(t *testing.T) {
	c := newNMClient()
	_, err := c.active(testUUID)
	if err == ReasonNoManager {
		t.Skip("no NetworkManager")
	}
	if err != ReasonInactive {
		t.Fatal(err)
	}
	if err := c.do(func(ctx context.Context, b *nmBus) error {
		all, err := b.activeConns(ctx)
		for p, m := range all {
			got, err := b.connection(ctx, p, m)
			if err == ReasonConnType {
				continue
			}
			if err != nil {
				t.Errorf("a %s connection: %v", strings.Trim(m["Type"].String(), `"`), err)
				continue
			}
			t.Logf("Wi-Fi %v, password %v, %d addresses", got.wifi, got.password, len(got.addrs)) // no names: they are private
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
