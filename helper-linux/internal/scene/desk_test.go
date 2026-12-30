package scene

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestSeatOf(t *testing.T) {
	for _, c := range []struct {
		v      any
		seated bool
		fails  bool
	}{
		{[]any{"seat0", dbus.ObjectPath("/org/freedesktop/login1/seat/seat0")}, true, false},
		{[]any{"", dbus.ObjectPath("/")}, false, false},
		{nil, false, true},
		{[]any{"seat0"}, false, true},
		{[]any{7, dbus.ObjectPath("/")}, false, true},
		{"", false, true},
	} {
		got, err := seatOf(c.v)
		if got != c.seated || (err != nil) != c.fails {
			t.Errorf("%v: %v %v", c.v, got, err)
		}
	}
}

func TestObjectOf(t *testing.T) {
	if p, ok := objectOf([]any{"c1", dbus.ObjectPath("/s/c1")}); !ok || p != "/s/c1" {
		t.Error(p, ok)
	}
	for _, v := range []any{nil, []any{"", dbus.ObjectPath("/")}, []any{"c1", "/s/c1"}, []any{"c1", dbus.ObjectPath("no path")}} {
		if p, ok := objectOf(v); ok {
			t.Errorf("%v: %q", v, p)
		}
	}
}

func TestJobOf(t *testing.T) {
	if p, ok := jobOf([]any{uint32(7), dbus.ObjectPath("/org/freedesktop/systemd1/job/7")}); !ok || p != "/org/freedesktop/systemd1/job/7" {
		t.Error(p, ok)
	}
	for _, v := range []any{nil, []any{uint32(0), dbus.ObjectPath("/")}, []any{"7", dbus.ObjectPath("/")}, []any{uint32(7), "/"}} {
		if p, ok := jobOf(v); ok {
			t.Errorf("%v: %q", v, p)
		}
	}
}

// The types that systemd wants for StartTransientUnit
func TestLaterProps(t *testing.T) {
	props := laterProps("/bin/x", []string{"-a", "b"})
	if s := dbus.SignatureOf("", "", props, []transientAux{}).String(); s != "ssa(sv)a(sa(sv))" {
		t.Error(s)
	}
	for _, p := range props {
		if p.Name != "ExecStart" {
			continue
		}
		if s := p.Value.Signature().String(); s != "a(sasb)" {
			t.Error(s)
		}
		if e := p.Value.Value().([]transientExec); len(e) != 1 || e[0].Path != "/bin/x" || !slices.Equal(e[0].Args, []string{"/bin/x", "-a", "b"}) {
			t.Errorf("%+v", e)
		}
	}
}

// TestDeskReal asks the real session bus and logind (opt-in like TestDBusLockReal; it does not lock anything).
func TestDeskReal(t *testing.T) {
	if os.Getenv("Y2_SCENE_INTEGRATION") != "1" {
		t.Skip("set Y2_SCENE_INTEGRATION=1 to ask a real GNOME session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	idle, err := Desk{}.Idle(ctx)
	t.Logf("idle=%s err=%v", idle, err)
	seated, serr := Desk{}.Seated(ctx)
	t.Logf("seated=%v err=%v", seated, serr)
	if err != nil {
		t.Fatal(err)
	}
}
