package shell

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// testHost starts shells directly, not through the user's service manager.
func testHost(t *testing.T, tmux bool) *Host {
	t.Helper()
	dir, err := os.MkdirTemp("", "y2")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir) // no ~/.profile or ~/.tmux.conf of the person who runs the tests
	t.Setenv("SHELL", "/bin/sh")
	h := &Host{Dir: filepath.Join(dir, "t"), Shell: "/bin/sh", Launch: func(bool) []string { return nil }}
	if tmux {
		if h.Tmux, err = exec.LookPath("tmux"); err != nil {
			t.Skip("no tmux")
		}
	}
	t.Cleanup(func() {
		if tmux {
			_ = run(h.tmux("kill-server"))
		}
		_ = os.RemoveAll(dir)
	})
	return h
}

func start(t *testing.T, h *Host, resumed bool) Terminal {
	t.Helper()
	term, r, err := h.Start(Size{Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = term.Close() })
	if r != resumed {
		t.Fatalf("resumed: %v", r)
	}
	return term
}

// expect types a line and waits for want in the output.
func expect(t *testing.T, term Terminal, line, want string) {
	t.Helper()
	if _, err := term.Write([]byte(line)); err != nil {
		t.Fatal(err)
	}
	found := make(chan string, 1)
	go func() {
		var all bytes.Buffer
		b := make([]byte, 4096)
		for !strings.Contains(all.String(), want) {
			n, err := term.Read(b)
			all.Write(b[:n])
			if err != nil {
				found <- all.String() + " (" + err.Error() + ")"
				return
			}
		}
		found <- ""
	}()
	select {
	case s := <-found:
		if s != "" {
			t.Fatalf("%q is not in the output: %q", want, s)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no %q in the output", want)
	}
}

func TestShellWithoutTmux(t *testing.T) {
	h := testHost(t, false)
	term := start(t, h, false)
	expect(t, term, "echo a$((40+2))b; stty size\r", "a42b")
	if err := term.Resize(Size{Cols: 100, Rows: 30}); err != nil {
		t.Fatal(err)
	}
	expect(t, term, "stty size\r", "30 100")
	expect(t, term, "echo pid=$$=\r", "pid=")
	pt := term.(*ptyTerminal)
	_ = term.Close()
	select {
	case <-pt.done: // SIGHUP
	case <-time.After(5 * time.Second):
		t.Fatal("the shell goes on without its terminal")
	}
	if h.Keeps() {
		t.Error("claims to keep the terminal")
	}
}

// A program that does not read its input holds up nothing for ever
func TestInputNotRead(t *testing.T) {
	old := inputWait
	inputWait = 100 * time.Millisecond
	defer func() { inputWait = old }()
	term := start(t, testHost(t, false), false)
	expect(t, term, "stty raw -echo; echo re''ady; sleep 100\r", "ready")
	done := make(chan error, 1)
	go func() {
		_, err := term.Write(bytes.Repeat([]byte("x"), 1<<20))
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still writing")
	}
}

func TestTmuxKeepsTerminal(t *testing.T) {
	h := testHost(t, true)
	term := start(t, h, false)
	expect(t, term, "X=kept; echo se''t\r", "set")
	_ = term.Close()
	term = start(t, h, true)
	expect(t, term, "echo =$X=\r", "=kept=")

	// Two devices share it
	other := start(t, h, true)
	expect(t, other, "echo =$X=2\r", "=kept=2")

	// What goes wrong when programs may do it: the clipboard, the title, and sequences passed on as they are
	expect(t, term, `printf '\033]52;c;aGVsbG8=\a\033]2;tit''le\a\033Ptmux;\033\033]52;c;aGVsbG8=\a\033\\'; echo do''ne`+"\r", "done")
	for opt, want := range map[string]string{"set-clipboard": "off", "allow-passthrough": "off", "set-titles": "off", "prefix": "None", "status": "off"} {
		out, err := exec.Command(h.Tmux, h.tmux("show-options", "-Av", "-t", "main", opt)[1:]...).CombinedOutput()
		if opt == "allow-passthrough" {
			out, err = exec.Command(h.Tmux, h.tmux("show-options", "-wgv", opt)[1:]...).CombinedOutput()
		}
		if opt == "set-clipboard" {
			out, err = exec.Command(h.Tmux, h.tmux("show-options", "-sv", opt)[1:]...).CombinedOutput()
		}
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("%s is %q (%v), not %s", opt, got, err, want)
		}
	}
	for table, only := range map[string][]string{"prefix": nil, "root": {"WheelUpPane", "WheelDownPane", "User0"}} {
		out, _ := exec.Command(h.Tmux, h.tmux("list-keys", "-T", table)[1:]...).Output()
		for l := range strings.Lines(string(out)) {
			if f := strings.Fields(l); len(f) < 4 || !slices.Contains(only, f[3]) {
				t.Errorf("tmux takes a key for itself (%s): %.300s", table, l)
			}
		}
	}
	// Leaving the shell ends it
	if _, err := term.Write([]byte("exit\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-term.(*ptyTerminal).done:
	case <-time.After(5 * time.Second):
		t.Fatal("the terminal goes on after exit")
	}
	start(t, h, false)
}

// The page scrolls with the wheel, and typing goes back to the newest line without losing what was typed
func TestTmuxScroll(t *testing.T) {
	const up, down, newest = "\x1b[<64;5;5M", "\x1b[<65;5;5M", "\x1b[24;9~"
	h := testHost(t, true)
	term := start(t, h, false)
	inMode := func() string {
		out, _ := exec.Command(h.Tmux, h.tmux("display-message", "-p", "-t", "main", "#{pane_in_mode}#{scroll_position}")[1:]...).Output()
		return strings.TrimSpace(string(out))
	}
	wait := func(what, want string) {
		t.Helper()
		got := ""
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if got = inMode(); got == want {
				return
			}
		}
		t.Fatalf("%s: %q, want %q", what, got, want)
	}
	write := func(s string) {
		t.Helper()
		if _, err := term.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	expect(t, term, "i=0; while [ $i -lt 200 ]; do echo line$i; i=$((i+1)); done; echo en''d\r", "end")
	write(strings.Repeat(up, 30))
	wait("scrolled up", "130")
	write(strings.Repeat(down, 10))
	wait("scrolled down", "120")
	write(newest)
	wait("newest", "0")
	write(newest) // nothing to go back from: not typed into the shell
	write(strings.Repeat(up, 3))
	wait("scrolled up again", "13")
	expect(t, term, "echo ty''ped\r", "typed")
	wait("typing", "0")
	write(strings.Repeat(up, 3))
	wait("scrolled up a third time", "13")
	expect(t, term, "\x1b[200~echo pas''ted\x1b[201~\r", "pasted")
	write(strings.Repeat(up, 2) + strings.Repeat(down, 2))
	wait("back at the end", "0")

	// A program that fills the screen gets the arrow keys, one that asked for the mouse gets the wheel
	expect(t, term, `stty raw -echo; printf '\033[?1049h'; echo re''ady; dd bs=1 count=3 2>/dev/null | od -c; echo do''ne`+"\r", "ready")
	write(up)
	expect(t, term, "", "A")
	expect(t, term, "", "done")
	expect(t, term, `printf '\033[?1000h\033[?1006h'; echo re''ady; dd bs=1 count=10 2>/dev/null | od -c; echo do''ne`+"\n", "ready")
	write(up)
	expect(t, term, "", "<   6   4")
	expect(t, term, "", "done")
}

// The clipboard sequences of a program do not come through
func TestTmuxDropsClipboard(t *testing.T) {
	h := testHost(t, true)
	term := start(t, h, false)
	if _, err := term.Write([]byte(`printf '\033]52;c;c2VjcmV0\a\033Ptmux;\033\033]52;c;c2VjcmV0\a\033\\\033]2;tit''le\a'; echo en''d` + "\r")); err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	b := make([]byte, 4096)
	for deadline := time.Now().Add(10 * time.Second); !strings.Contains(all.String(), "end") && time.Now().Before(deadline); {
		n, err := term.Read(b)
		all.Write(b[:n])
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"\x1b]52", "\x1b]2;", "\x1b]0;", "\x1bP"} {
		if strings.Contains(all.String(), bad) {
			t.Errorf("%q came through: %q", bad, all.String())
		}
	}
}

func TestLaunch(t *testing.T) {
	h := &Host{Shell: "/bin/zsh"}
	a := h.launch(false)
	if a[0] != "systemd-run" || !slices.Contains(a, "--user") || !slices.Contains(a, "--unit="+TerminalUnit) || a[len(a)-1] != "--" {
		t.Errorf("%q", a)
	}
	if slices.ContainsFunc(a, func(s string) bool { return strings.Contains(s, "~") }) { // systemd-run does not know it
		t.Errorf("%q", a)
	}
	if a = h.launch(true); !slices.Contains(a, "--pty") || !slices.Contains(a, "--wait") || a[len(a)-1] != "--" {
		t.Errorf("%q", a)
	}
}

// screenSaver answers like the lock screen of a desktop
type screenSaver struct{ on bool }

func (s screenSaver) GetActive() (bool, *dbus.Error) { return s.on, nil }

// login1 answers like logind, about one session
type login1 struct{ props map[string]dbus.Variant }

const session1 = "/org/freedesktop/login1/session/_31"

type login1Session struct {
	ID   string
	UID  uint32
	User string
	Seat string
	Path dbus.ObjectPath
}

func (login1) ListSessions() ([]login1Session, *dbus.Error) {
	return []login1Session{{"1", 1000, "me", "seat0", session1}}, nil
}

func (l login1) GetAll(string) (map[string]dbus.Variant, *dbus.Error) { return l.props, nil }

// A session whose lock state cannot be read counts as locked; one that is closing does not count
func TestLoginSessions(t *testing.T) {
	connect := testBus(t)
	d := connect()
	v := dbus.MakeVariant
	for name, c := range map[string]struct {
		props map[string]dbus.Variant
		want  []loginSession
	}{
		"unlocked":     {map[string]dbus.Variant{"Type": v("wayland"), "LockedHint": v(false)}, []loginSession{{1000, "wayland", false}}},
		"locked":       {map[string]dbus.Variant{"Type": v("wayland"), "LockedHint": v(true)}, []loginSession{{1000, "wayland", true}}},
		"not told":     {map[string]dbus.Variant{"Type": v("x11")}, []loginSession{{1000, "x11", true}}},
		"another type": {map[string]dbus.Variant{"Type": v("x11"), "LockedHint": v("no")}, []loginSession{{1000, "x11", true}}},
		"closing":      {map[string]dbus.Variant{"Type": v("x11"), "LockedHint": v(false), "State": v("closing")}, nil},
	} {
		s := connect()
		l := login1{c.props}
		if err := s.Export(l, "/org/freedesktop/login1", ldName+".Manager"); err != nil {
			t.Fatal(err)
		}
		if err := s.Export(l, session1, "org.freedesktop.DBus.Properties"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.RequestName(ldName, dbus.NameFlagDoNotQueue); err != nil {
			t.Fatal(err)
		}
		if got, err := loginSessions(t.Context(), d); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %+v %v", name, got, err)
		}
		_, _ = s.ReleaseName(ldName)
	}
}

func TestFrameLimit(t *testing.T) {
	head := func(n uint32) []byte { return binary.BigEndian.AppendUint32([]byte{'D'}, n) }
	if _, _, err := readFrame(bytes.NewReader(append(head(maxFrame+1), make([]byte, maxFrame+1)...))); err == nil {
		t.Error("a frame that is too large was read")
	}
	if _, p, err := readFrame(bytes.NewReader(append(head(maxFrame), make([]byte, maxFrame)...))); err != nil || len(p) != maxFrame {
		t.Errorf("%d %v", len(p), err)
	}
}

// The owner's own tmux works in the terminal as anywhere else: with its usual socket, its keys and its bar
func TestOwnersTmux(t *testing.T) {
	h := testHost(t, true)
	sock := filepath.Join(filepath.Dir(h.Dir), "mine")
	mine := func(args ...string) string {
		out, _ := exec.Command(h.Tmux, append([]string{"-S", sock, "-f", "/dev/null"}, args...)...).CombinedOutput()
		return strings.TrimSpace(string(out))
	}
	t.Cleanup(func() { mine("kill-server") })
	term := start(t, h, false)
	expect(t, term, "echo \"<$TMUX$TMUX_PANE>\"\r", "<>")
	expect(t, term, h.Tmux+" -S "+sock+" -f /dev/null new-session -s own\r", "[own]")
	expect(t, term, "\x02\"", "") // the key that the outer tmux must leave alone
	for range 100 {
		if mine("display-message", "-p", "-t", "own", "#{window_panes}") == "2" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if n := mine("display-message", "-p", "-t", "own", "#{window_panes}"); n != "2" {
		t.Errorf("the prefix key did not reach the owner's tmux: %s", n)
	}
	// It is not part of the terminal: it goes on when that ends
	_ = run(h.tmux("kill-server"))
	if s := mine("list-sessions", "-F", "#{session_name}"); s != "own" {
		t.Errorf("the owner's session is gone: %s", s)
	}
}

// The terminal is not taken for one inside the tmux of whoever started the service, and nobody else gets at its socket
func TestOwnTmux(t *testing.T) {
	h := testHost(t, true)
	t.Setenv("TMUX", "/tmp/other,1,0")
	t.Setenv("TMUX_PANE", "%7")
	for _, e := range environ() {
		if strings.HasPrefix(e, "TMUX") {
			t.Error(e)
		}
	}
	if err := os.Mkdir(h.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	start(t, h, false)
	if fi, err := os.Stat(h.Dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("others can get at the directory: %v %v", fi, err)
	}
}

// testBus starts a bus of our own. The real ones are never used.
func testBus(t *testing.T) func() *dbus.Conn {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir := t.TempDir()
	addr, conf := "unix:path="+filepath.Join(dir, "bus"), filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(conf, []byte(`<busconfig><type>custom</type><listen>`+addr+`</listen><auth>EXTERNAL</auth>
<policy context="default"><allow send_destination="*"/><allow own="*"/><allow receive_sender="*"/></policy></busconfig>`), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := exec.Command(bin, "--nofork", "--config-file="+conf)
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = daemon.Process.Kill(); _ = daemon.Wait() })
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

// Which service is asked whether the screen is locked
func TestSaver(t *testing.T) {
	connect := testBus(t)
	d := &Desktop{sess: connect()}
	own := func(name, path string, answer any) *dbus.Conn {
		c := connect()
		if answer != nil {
			if err := c.Export(answer, dbus.ObjectPath(path), name); err != nil {
				t.Fatal(err)
			}
		}
		if r, err := c.RequestName(name, dbus.NameFlagDoNotQueue); err != nil || r != dbus.RequestNameReplyPrimaryOwner {
			t.Fatal(r, err)
		}
		return c
	}
	want := func(what string, sv saver) {
		t.Helper()
		if got := d.saver(t.Context()); got != sv {
			t.Errorf("%s: %v, want %v", what, got, sv)
		}
	}
	const gnome, free = "org.gnome.ScreenSaver", "org.freedesktop.ScreenSaver"
	want("nobody is there", saverAbsent)
	kde := own(free, "/org/freedesktop/ScreenSaver", screenSaver{true})
	want("KDE, locked", saverOn)
	g := own(gnome, "/org/gnome/ScreenSaver", screenSaver{false})
	want("GNOME comes first", saverOff)
	_, _ = g.ReleaseName(gnome)
	_, _ = kde.ReleaseName(free)
	own(free, "/org/freedesktop/ScreenSaver", nil)
	want("it is there, but does not answer", saverUnknown)
}

// A desktop that logind takes for a login on a text console
func TestDisplayServer(t *testing.T) {
	dir, err := os.MkdirTemp("", "y2") // a short path, for the sockets
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	x, wl := filepath.Join(dir, "X*"), filepath.Join(dir, "wayland-*")
	want := func(what string, there bool) {
		t.Helper()
		if got := displayServer(t.Context(), x, wl); got != there {
			t.Errorf("%s: %v", what, got)
		}
	}
	want("a server", false)
	for _, name := range []string{"X0", "wayland-1"} {
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(dir, name), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		want(name, true)
		for uid, there := range map[uint32]bool{0: true, uint32(os.Getuid()) + 1: false} {
			lstat = func(_ string, st *syscall.Stat_t) error { st.Uid = uid; return nil }
			want(fmt.Sprintf("%s of the user %d", name, uid), there)
		}
		lstat = syscall.Lstat
		l.SetUnlinkOnClose(false)
		_ = l.Close()
		want(name+", left over", false)
	}
	if err := os.WriteFile(filepath.Join(dir, "wayland-1.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want("a lock file", false)
}

func TestLockState(t *testing.T) {
	me, them := uint32(1000), uint32(120)
	wayland := func(uid uint32, locked bool) loginSession { return loginSession{uid, "wayland", locked} }
	for name, c := range map[string]struct {
		all  []loginSession
		sv   saver
		want LockState
	}{
		"server":                        {[]loginSession{{me, "tty", false}}, saverAbsent, LockNoDesktop},
		"server, nobody":                {nil, saverAbsent, LockNoDesktop},
		"unlocked":                      {[]loginSession{wayland(me, false)}, saverOff, LockOff},
		"locked":                        {[]loginSession{wayland(me, true)}, saverOn, LockOn},
		"only logind says so":           {[]loginSession{wayland(me, true)}, saverOff, LockOn},
		"only the desktop says so":      {[]loginSession{wayland(me, false)}, saverOn, LockOn},
		"one of two is locked":          {[]loginSession{wayland(me, false), {me, "x11", true}}, saverOff, LockOn},
		"desktop does not answer":       {[]loginSession{wayland(me, false)}, saverUnknown, LockUnknown},
		"a desktop that does not tell":  {[]loginSession{{me, "x11", false}}, saverAbsent, LockUnknown},
		"it does not tell, logind does": {[]loginSession{{me, "x11", true}}, saverAbsent, LockOn},
		"login screen":                  {[]loginSession{wayland(them, false)}, saverAbsent, LockOn},
		"login screen, and me over SSH": {[]loginSession{wayland(them, false), {me, "tty", false}}, saverAbsent, LockOn},
		"locked terminal is no desktop": {[]loginSession{{me, "tty", true}}, saverAbsent, LockNoDesktop},
		"desktop without a session":     {nil, saverOff, LockOff},
	} {
		if got := lockState(me, c.all, c.sv); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}
