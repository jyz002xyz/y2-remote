//go:build windows

package video

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

// StartWincap returns a Starter that runs the y2-wincap executable at path. The child gets only its standard handles
// and the write end of a new metadata pipe (PROC_THREAD_ATTRIBUTE_HANDLE_LIST through AdditionalInheritedHandles), no
// console window, and the helper's own token (under the secure helper: the restricted SYSTEM token and the job object
// of docs/HELPER-WINDOWS.md section 6, which it inherits).
func StartWincap(path string) Starter {
	return func(ctx context.Context, args func(uintptr) []string) (Process, error) {
		mr, mw, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		h := windows.Handle(mw.Fd())
		if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
			mr.Close()
			mw.Close()
			return nil, err
		}
		cmd := exec.CommandContext(ctx, path, args(uintptr(h))...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:                 true,
			CreationFlags:              windows.CREATE_NO_WINDOW,
			AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(h)},
		}
		p := &wincapProc{cmd: cmd, meta: mr}
		cmd.Stderr = &p.stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			mr.Close()
			mw.Close()
			return nil, err
		}
		stdin, err := cmd.StdinPipe()
		if err != nil {
			mr.Close()
			mw.Close()
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			mr.Close()
			mw.Close()
			return nil, err
		}
		mw.Close() // only the child holds the write end now
		p.stdout, p.stdin = stdout, stdin
		return p, nil
	}
}

type wincapProc struct {
	cmd    *exec.Cmd
	stdout io.Reader
	stdin  io.WriteCloser
	meta   *os.File
	stderr tailBuffer
}

func (p *wincapProc) Stdout() io.Reader { return p.stdout }
func (p *wincapProc) Meta() io.Reader   { return p.meta }
func (p *wincapProc) Stdin() io.Writer  { return p.stdin }

func (p *wincapProc) Kill() {
	_ = p.stdin.Close() // y2-wincap exits at the end of its input
	_ = p.cmd.Process.Kill()
}

func (p *wincapProc) Wait() (string, error) {
	err := p.cmd.Wait()
	p.meta.Close()
	return strings.TrimSpace(p.stderr.String()), err
}

// tailBuffer keeps the first 4 KiB of y2-wincap's standard error (its logs carry no user content).
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (t *tailBuffer) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if room := 4096 - t.buf.Len(); room > 0 {
		t.buf.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}
