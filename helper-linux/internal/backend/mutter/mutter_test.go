package mutter

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// Only the modes in which the display is off count as off: not "on", not "unsupported" (-1, a virtual display) and not a
// value of another type.
func TestPowerSaveOff(t *testing.T) {
	for _, c := range []struct {
		v    any
		want bool
	}{{int32(0), false}, {int32(1), true}, {int32(2), true}, {int32(3), true}, {int32(-1), false}, {uint32(3), false}, {nil, false}} {
		if got := powerSaveOff(c.v); got != c.want {
			t.Errorf("powerSaveOff(%T %v) = %v, want %v", c.v, c.v, got, c.want)
		}
	}
}

// state mimics a GetCurrentState reply (godbus converts a(ssss)... to [][]any).
func state(lms ...[]any) []any {
	return []any{uint32(1), [][]any{}, lms, map[string]any{}}
}

// monitor is one entry of GetCurrentState's monitors (the current mode is w x h).
func monitor(connector string, w, h int32) []any {
	modes := [][]any{
		{"other", int32(1920), int32(1080), 60.0, 1.0, []float64{1}, map[string]dbus.Variant{}},
		{"cur", w, h, 60.0, 1.667, []float64{1, 1.667}, map[string]dbus.Variant{"is-current": dbus.MakeVariant(true)}},
	}
	return []any{[]any{connector, "v", "p", "s"}, modes, map[string]dbus.Variant{}}
}

func lmT(transform uint32, connectors ...string) []any {
	l := lm(false, connectors...)
	l[2] = 1.6666666269302368
	l[3] = transform
	return l
}

// owner is the only sender that counts.
type owner string

func (o owner) Sent(sender string) bool { return sender == string(o) }

func TestClosedSoon(t *testing.T) {
	s := &session{rdPath: "/rd", stPath: "/st", rdOwner: owner(":1.5"), scOwner: owner(":1.5")}
	closed := func(sender string, path dbus.ObjectPath) *dbus.Signal {
		return &dbus.Signal{Sender: sender, Path: path, Name: rdSession + ".Closed"}
	}
	for name, c := range map[string]struct {
		sigs []*dbus.Signal
		want bool
	}{
		"closed":                {[]*dbus.Signal{{Sender: ":1.5", Path: "/rd", Name: rdSession + ".Other"}, closed(":1.5", "/rd")}, true},
		"sent by someone else":  {[]*dbus.Signal{closed(":1.9", "/rd")}, false},
		"of something else":     {[]*dbus.Signal{closed(":1.5", "/st")}, false},
		"nothing until timeout": {nil, false},
	} {
		sig := make(chan *dbus.Signal, 2)
		for _, v := range c.sigs {
			sig <- v
		}
		if got := s.closedSoon(sig, 50*time.Millisecond); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	sig := make(chan *dbus.Signal)
	close(sig)
	if s.closedSoon(sig, time.Minute) {
		t.Error("the end of the bus connection was taken as closed on the host")
	}
}

func TestGoneAlready(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{dbus.ErrClosed, false}, // the bus connection ended: says nothing about the session
		{dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, false},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, false},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, true},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}, true},
	} {
		if got := goneAlready(c.err); got != c.want {
			t.Errorf("%v: %v", c.err, got)
		}
	}
}

func TestPointerExtent(t *testing.T) {
	body := []any{uint32(1), [][]any{monitor("eDP-1", 2560, 1600), monitor("HDMI-1", 1920, 1080)},
		[][]any{lmT(0, "eDP-1"), lmT(1, "HDMI-1")}, map[string]dbus.Variant{}}
	if w, h, err := PointerExtent(body, "eDP-1"); err != nil || w != 2560 || h != 1600 {
		t.Errorf("eDP-1: %v %v %v", w, h, err)
	}
	// Rotated by 90 degrees: width and height are swapped
	if w, h, err := PointerExtent(body, "HDMI-1"); err != nil || w != 1080 || h != 1920 {
		t.Errorf("HDMI-1 (rotated): %v %v %v", w, h, err)
	}
	if _, _, err := PointerExtent(body, "DP-9"); err == nil {
		t.Error("a missing monitor should be an error")
	}
	nocur := []any{uint32(1), [][]any{{[]any{"eDP-1", "v", "p", "s"}, [][]any{}, map[string]dbus.Variant{}}}, [][]any{}, map[string]dbus.Variant{}}
	if _, _, err := PointerExtent(nocur, "eDP-1"); err == nil {
		t.Error("no current mode should be an error")
	}
}

func lm(primary bool, connectors ...string) []any {
	var mons [][]any
	for _, c := range connectors {
		mons = append(mons, []any{c, "vendor", "product", "serial"})
	}
	return []any{int32(0), int32(0), 1.0, uint32(0), primary, mons, map[string]any{}}
}

func TestPrimaryConnector(t *testing.T) {
	cases := []struct {
		body []any
		want string
	}{
		{state(lm(true, "eDP-1")), "eDP-1"},
		{state(lm(false, "HDMI-1"), lm(true, "eDP-1")), "eDP-1"},
		{state(lm(false, "DP-2"), lm(false, "eDP-1")), "DP-2"}, // without a primary monitor, the first one
		{state(lm(true, "DP-1", "DP-2")), "DP-1"},              // with mirroring, the first monitor
	}
	for i, c := range cases {
		got, err := PrimaryConnector(c.body)
		if err != nil || got != c.want {
			t.Errorf("%d: got %q, %v want %q", i, got, err, c.want)
		}
	}
}

func TestPrimaryConnectorErrors(t *testing.T) {
	for i, body := range [][]any{
		nil,
		{uint32(1), [][]any{}},
		state(),
		state(lm(true)),
		state([]any{int32(0)}),
		{uint32(1), [][]any{}, "x", nil},
	} {
		if _, err := PrimaryConnector(body); err == nil {
			t.Errorf("%d: should be an error", i)
		}
	}
}

func TestChooseCapture(t *testing.T) {
	seat0 := []any{uint32(1), [][]any{monitor("eDP-1", 2560, 1600)}, [][]any{lmT(0, "eDP-1")}}
	withVirtual := []any{uint32(1), [][]any{monitor("eDP-1", 2560, 1600), monitor("Meta-0", 1280, 720)}, [][]any{lmT(0, "eDP-1"), lmT(0, "Meta-0")}}
	headless := []any{uint32(1), [][]any{}, [][]any{}}
	headlessWithVirtual := []any{uint32(1), [][]any{monitor("Meta-3", 1280, 720)}, [][]any{lmT(0, "Meta-3")}}
	cases := []struct {
		capture string
		body    []any
		want    string
	}{
		{"auto", seat0, CaptureMonitor},
		{"", seat0, CaptureMonitor},
		{"auto", withVirtual, CaptureMonitor}, // virtual monitors do not count as physical monitors
		{"auto", headless, CaptureVirtual},
		{"auto", headlessWithVirtual, CaptureVirtual},
		{"monitor", headless, CaptureMonitor}, // explicit values are kept as they are (Open fails)
		{"virtual", seat0, CaptureVirtual},
	}
	for _, c := range cases {
		got, err := ChooseCapture(c.capture, c.body)
		if err != nil || got != c.want {
			t.Errorf("%q: %q %v (want %q)", c.capture, got, err, c.want)
		}
	}
	if _, err := ChooseCapture("window", seat0); err == nil {
		t.Error("an unknown method should be rejected")
	}
	if got := VirtualMonitors(withVirtual); len(got) != 1 || got[0] != "Meta-0" {
		t.Errorf("virtual monitors %v", got)
	}
	if got := PhysicalMonitors(withVirtual); len(got) != 1 || got[0] != "eDP-1" {
		t.Errorf("physical monitors %v", got)
	}
}

func TestVirtualProperties(t *testing.T) {
	p := VirtualProperties(1280, 720, 30)
	if sig := dbus.SignatureOf(p).String(); sig != "a{sv}" {
		t.Fatal(sig)
	}
	if got := p["modes"].Signature().String(); got != "aa{sv}" {
		t.Fatalf("type of modes %s", got)
	}
	modes := p["modes"].Value().([]map[string]dbus.Variant)
	if len(modes) != 1 {
		t.Fatal(len(modes))
	}
	m := modes[0]
	if got := m["size"].Signature().String(); got != "(uu)" {
		t.Fatalf("type of size %s", got)
	}
	if m["is-preferred"].Value() != true || m["refresh-rate"].Value() != 30.0 {
		t.Fatalf("%v", m)
	}
	if p["cursor-mode"].Value() != uint32(cursorEmbedded) {
		t.Fatal("cursor-mode")
	}
	if _, ok := VirtualProperties(1280, 720, 0)["modes"].Value().([]map[string]dbus.Variant)[0]["refresh-rate"]; ok {
		t.Fatal("refresh 0 must not be set")
	}
}

// Cursor handling values (Mutter's cursor-mode: 0 hidden, 1 embedded, 2 metadata). Empty is embedded as before
func TestCursorModeValue(t *testing.T) {
	for in, want := range map[string]uint32{"": 1, CursorEmbedded: 1, CursorHidden: 0, CursorMetadata: 2} {
		got, err := cursorModeValue(in)
		if err != nil || got != want {
			t.Errorf("%q: got %d,%v want %d", in, got, err, want)
		}
	}
	if _, err := cursorModeValue("bogus"); err == nil {
		t.Error("accepted an unknown value")
	}
	if virtualProperties(1280, 720, 30, 2)["cursor-mode"].Value() != uint32(2) {
		t.Error("cursor-mode of virtualProperties")
	}
}
