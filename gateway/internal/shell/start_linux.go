package shell

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
)

//go:embed tmux.conf
var tmuxConf []byte

// TerminalUnit is the unit that the programs in the terminal run in.
const TerminalUnit = "y2-remote-terminal.service"

// Host starts the owner's shell with systemd-run, as a unit of its own next to the service. So the shell does not
// inherit the restrictions of the service (with NoNewPrivileges, sudo would not work), and it goes on when the service
// is restarted. With tmux, it also goes on when the device disconnects.
type Host struct {
	Dir   string // private directory (0700) for the socket and the settings of tmux
	Shell string // the owner's shell
	Tmux  string // path of tmux ("": without it)
	// Launch is put before a command that is to run outside of the service (nil: systemd-run). Tests replace it, so
	// that they do not need, or touch, the user's service manager.
	Launch func(pty bool) []string

	mu sync.Mutex
}

// NewHost looks for the shell and for tmux.
func NewHost(dir string) *Host {
	h := &Host{Dir: dir, Shell: loginShell()}
	h.Tmux, _ = exec.LookPath("tmux")
	return h
}

func loginShell() string {
	if b, err := os.ReadFile("/etc/passwd"); err == nil {
		uid := strconv.Itoa(os.Getuid())
		for l := range strings.Lines(string(b)) {
			if f := strings.Split(strings.TrimSpace(l), ":"); len(f) == 7 && f[2] == uid && filepath.IsAbs(f[6]) {
				return f[6]
			}
		}
	}
	if s := os.Getenv("SHELL"); filepath.IsAbs(s) { // the user comes from a directory service
		return s
	}
	return "/bin/sh"
}

// Keeps implements Starter.
func (h *Host) Keeps() bool { return h.Tmux != "" }

func (h *Host) launch(pty bool) []string {
	if h.Launch != nil {
		return h.Launch(pty)
	}
	// It starts in the home directory: the default of units of the user's service manager
	a := []string{"systemd-run", "--user", "--quiet", "--collect", "--setenv=SHELL=" + h.Shell,
		"--description=y2-remote terminal"}
	if pty {
		return append(a, "--pty", "--wait", "--")
	}
	return append(a, "--unit="+TerminalUnit, "--service-type=forking", "--")
}

func (h *Host) tmux(args ...string) []string {
	return append([]string{h.Tmux, "-u", "-S", filepath.Join(h.Dir, "tmux.sock"), "-f", filepath.Join(h.Dir, "tmux.conf")}, args...)
}

func run(argv []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.WaitDelay = time.Second
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", filepath.Base(argv[0]), err, bytes.TrimSpace(out.Bytes()))
	}
	return nil
}

func environ() []string {
	env := []string{"TERM=xterm-256color"}
	for _, e := range os.Environ() {
		if k, _, _ := strings.Cut(e, "="); k != "TERM" && k != "TMUX" && k != "TMUX_PANE" {
			env = append(env, e)
		}
	}
	return env
}

// Start implements Starter.
func (h *Host) Start(z Size) (Terminal, bool, error) {
	if h.Shell == "" {
		return nil, false, errors.New("no shell")
	}
	h.mu.Lock() // two devices at once must not both start tmux
	defer h.mu.Unlock()
	if h.Tmux == "" {
		argv := append(h.launch(true), h.Shell, "-l")
		t, err := startPTY(command(argv), z)
		if err != nil {
			return nil, false, err
		}
		return t, false, nil
	}
	if err := fsutil.EnsurePrivateDir(h.Dir); err != nil {
		return nil, false, err
	}
	resumed := run(h.tmux("has-session", "-t", "=main")) == nil
	if !resumed {
		if err := fsutil.WriteFileAtomic(filepath.Join(h.Dir, "tmux.conf"), tmuxConf); err != nil {
			return nil, false, err
		}
		argv := append(h.launch(false), h.tmux("new-session", "-d", "-s", "main", "-x", strconv.Itoa(z.Cols), "-y", strconv.Itoa(z.Rows))...)
		if err := run(argv); err != nil {
			return nil, false, err
		}
	}
	t, err := startPTY(command(h.tmux("attach-session", "-t", "=main")), z)
	if err != nil {
		return nil, false, err
	}
	return t, resumed, nil
}

func command(argv []string) *exec.Cmd {
	c := exec.Command(argv[0], argv[1:]...)
	c.Env = environ()
	return c
}
