package scene

import (
	"context"
	"errors"
	"os"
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

// A desktop in front of the machine next to a headless one: it is not certain which of them GNOME would lock
func TestSameSeat(t *testing.T) {
	for _, c := range []struct {
		seats  []bool
		seated bool
		which  bool
		fails  bool
	}{
		{[]bool{false}, false, false, false},
		{[]bool{true}, true, false, false},
		{[]bool{false, false}, false, false, false},
		{[]bool{true, true}, true, false, false},
		{[]bool{false, true}, false, true, true},
		{[]bool{true, false}, false, true, true},
		{nil, false, false, true},
	} {
		got, err := sameSeat(c.seats)
		if got != c.seated || (err != nil) != c.fails || errors.Is(err, ErrWhichDesktop) != c.which {
			t.Errorf("%v: %v %v", c.seats, got, err)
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

// TestDeskReal asks the real logind (opt-in like TestDBusLockReal; it does not lock anything).
func TestDeskReal(t *testing.T) {
	if os.Getenv("Y2_SCENE_INTEGRATION") != "1" {
		t.Skip("set Y2_SCENE_INTEGRATION=1 to ask a real GNOME session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	seated, err := Desk{}.Seated(ctx)
	t.Logf("seated=%v err=%v", seated, err)
	if err != nil {
		t.Fatal(err)
	}
}
