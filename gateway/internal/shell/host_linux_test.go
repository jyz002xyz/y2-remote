package shell

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	for _, table := range []string{"prefix", "root"} {
		if out, _ := exec.Command(h.Tmux, h.tmux("list-keys", "-T", table)[1:]...).Output(); len(bytes.TrimSpace(out)) != 0 {
			t.Errorf("tmux takes keys for itself (%s): %.300s", table, out)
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
	if a = h.launch(true); !slices.Contains(a, "--pty") || !slices.Contains(a, "--wait") || a[len(a)-1] != "--" {
		t.Errorf("%q", a)
	}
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
		"not GNOME":                     {[]loginSession{{me, "x11", false}}, saverAbsent, LockOff},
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
