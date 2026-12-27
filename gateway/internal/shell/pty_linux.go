package shell

import (
	"errors"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// ptyTerminal is a command running in a pseudo terminal.
type ptyTerminal struct {
	*os.File // the side of the terminal that we hold
	cmd      *exec.Cmd
	once     sync.Once
	done     chan struct{}
}

// startPTY runs cmd in a new pseudo terminal, as the leader of a session of its own.
func startPTY(cmd *exec.Cmd, z Size) (*ptyTerminal, error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	s, err := openPeer(m)
	if err != nil {
		_ = m.Close()
		return nil, err
	}
	defer s.Close()
	t := &ptyTerminal{File: m, cmd: cmd, done: make(chan struct{})}
	if err := t.Resize(z); err != nil {
		_ = m.Close()
		return nil, err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = s, s, s
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		_ = m.Close()
		return nil, err
	}
	go func() {
		_ = cmd.Wait()
		close(t.done)
	}()
	return t, nil
}

// control runs f on the descriptor without making the file blocking.
func control(f *os.File, fn func(fd int) error) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ferr error
	if err := rc.Control(func(fd uintptr) { ferr = fn(int(fd)) }); err != nil {
		return err
	}
	return ferr
}

func openPeer(m *os.File) (*os.File, error) {
	var n int
	err := control(m, func(fd int) error {
		if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
			return err
		}
		var err error
		n, err = unix.IoctlGetInt(fd, unix.TIOCGPTN)
		return err
	})
	if err != nil {
		return nil, err
	}
	return os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
}

// Resize implements Terminal.
func (t *ptyTerminal) Resize(z Size) error {
	if !z.Valid() {
		return errors.New("invalid size")
	}
	return control(t.File, func(fd int) error {
		return unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(z.Rows), Col: uint16(z.Cols)})
	})
}

// inputWait is how long input waits for a program that does not read it.
var inputWait = 10 * time.Second

// Write implements Terminal. What a program does not read in time is dropped, so that a disconnection is still noticed.
func (t *ptyTerminal) Write(p []byte) (int, error) {
	_ = t.File.SetWriteDeadline(time.Now().Add(inputWait))
	if n, err := t.File.Write(p); err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return n, err
	}
	return len(p), nil
}

// Close closes the terminal: the command gets SIGHUP from the kernel, as when a terminal window is closed.
func (t *ptyTerminal) Close() error {
	t.once.Do(func() { _ = t.File.Close() })
	return nil
}
