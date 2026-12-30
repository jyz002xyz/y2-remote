package scene

import (
	"context"
	"net"
	"os"
	"path/filepath"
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

func TestStarted(t *testing.T) {
	none, waits := []any{uint32(0), dbus.ObjectPath("/")}, []any{uint32(7), dbus.ObjectPath("/org/freedesktop/systemd1/job/7")}
	for _, c := range []struct {
		job   any
		state any
		ready bool
		fails bool
	}{
		{waits, "inactive", false, false}, // its turn has not come
		{waits, "activating", false, false},
		{waits, "active", true, false},
		{none, "active", true, false}, // it started between the two questions, or before them
		{none, "activating", false, false},
		{none, "inactive", false, true},
		{none, "failed", false, true},
		{none, "deactivating", false, true},
		{nil, nil, false, true},
	} {
		if ready, err := started(c.job, c.state); ready != c.ready || (err != nil) != c.fails {
			t.Errorf("%v %v: %v %v", c.job, c.state, ready, err)
		}
	}
}

func TestReady(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "n")
	l, err := net.ListenPacket("unixgram", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Setenv("NOTIFY_SOCKET", sock)
	if err := Ready(); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	l.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, _, err := l.ReadFrom(b); err != nil || string(b[:n]) != "READY=1" {
		t.Errorf("%q %v", b[:n], err)
	}
	t.Setenv("NOTIFY_SOCKET", "")
	if Ready() == nil {
		t.Error("no socket, no error")
	}
}

// TestLaterReal starts units in the systemd of the user who runs it (opt-in: only for a machine made for tests). The
// program that they run is this test.
func TestLaterReal(t *testing.T) {
	if os.Getenv("Y2_SCENE_SYSTEMD") != "1" {
		t.Skip("set Y2_SCENE_SYSTEMD=1 to start units in the systemd of this user")
	}
	for i := range 60 {
		for _, c := range []struct {
			what string
			args []string
			runs bool
		}{
			{"does its work", []string{"-test.run=^TestLaterChild$"}, true},
			{"does not know the arguments", []string{"-lock-watch-of-another-version", "x"}, false},
			{"ends without a word", []string{"-test.run=^$"}, false},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := (Desk{}).Later(ctx, c.args...); (err == nil) != c.runs {
				t.Errorf("%d, a program that %s: %v", i, c.what, err)
			}
			cancel()
		}
	}
}

// TestLaterChild is what TestLaterReal starts.
func TestLaterChild(t *testing.T) {
	if os.Getenv("NOTIFY_SOCKET") == "" {
		t.Skip("only as a unit of TestLaterReal")
	}
	if err := Ready(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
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
