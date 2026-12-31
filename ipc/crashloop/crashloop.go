// Package crashloop keeps a service that crashes again and again from being started without end. systemd's own limit
// (StartLimitBurst=) does not do: it also counts the starts of a gateway that waits for Tailscale, which may take long.
//
// Each start is noted in a file, and an orderly end, with whatever exit code, takes the note away. What is left are the
// starts that ended in a crash. The file is in the runtime directory, so a reboot begins anew.
package crashloop

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// After Limit crashes, of starts not longer than Window ago, the service is not started again (docs/CONFIGURATION.md).
const (
	Limit  = 5
	Window = 10 * time.Minute
)

// Begin is called when a service (gateway, helper) starts, before anything that could crash. If it returns an error, the
// service must end with conffile.ExitCode, after which the user units do not restart it. Otherwise end has to be called
// before every orderly end, and before the program replaces itself. Only a program that systemd started counts.
func Begin(name string) (end func(), err error) {
	sock, serr := ipc.DefaultSocketPath()
	if serr != nil || os.Getenv("SYSTEMD_EXEC_PID") != strconv.Itoa(os.Getpid()) {
		return func() {}, nil
	}
	b, _ := os.ReadFile("/proc/self/cgroup")
	return begin(filepath.Join(filepath.Dir(sock), unit(string(b), name)+".starts"), time.Now())
}

// unit returns the name of the unit this program runs in, or else name: a second gateway or helper of the same user, in
// a unit of its own, has its own crashes.
func unit(cgroup, name string) string {
	for l := range strings.Lines(cgroup) {
		if _, p, ok := strings.Cut(strings.TrimSpace(l), "::"); ok {
			if u, ok := strings.CutSuffix(filepath.Base(p), ".service"); ok && u != "" {
				return u
			}
		}
	}
	return name
}

func begin(path string, now time.Time) (end func(), err error) {
	var crashed []string
	b, _ := safefile.ReadFile(path) // no file: no crash
	for _, l := range strings.Fields(string(b)) {
		n, err := strconv.ParseInt(l, 10, 64)
		if age := now.Sub(time.Unix(n, 0)); err == nil && age > -Window && age < Window { // the clock may have been set back
			crashed = append(crashed, l)
		}
	}
	if len(crashed) >= Limit {
		_ = os.Remove(path) // whoever starts it by hand gets as many tries again
		return func() {}, fmt.Errorf("it crashed %d times within %v. See the log for why; systemctl --user start starts it again", len(crashed), Window)
	}
	// If the note cannot be kept, the service runs all the same
	write(path, append(crashed[:len(crashed):len(crashed)], strconv.FormatInt(now.Unix(), 10)))
	return func() { write(path, crashed) }, nil
}

func write(path string, starts []string) {
	if len(starts) == 0 {
		_ = os.Remove(path)
		return
	}
	_ = safefile.WriteFileAtomic(path, []byte(strings.Join(starts, "\n")+"\n"))
}
