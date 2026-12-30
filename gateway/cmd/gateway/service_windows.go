//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// The gateway as a Windows service (docs/HELPER-WINDOWS.md section 1, decision D16): the service y2-remote-gateway runs
// gateway.exe as the virtual account NT SERVICE\y2-remote-gateway. The service manager starts it with the command line
// registered by the installer; the gateway then runs as when started by hand, with these differences:
//
//   - a stop or shutdown request from the service manager stops it as Ctrl+C does
//   - logs go to the Windows Event Log (Application, source y2-remote-gateway) instead of standard error
//   - a settings change that needs a restart ends the service with the service-specific exit code 75
//     (ExitRestartFailed); the installer sets recovery actions that start it again (Windows has no exec)
const serviceName = "y2-remote-gateway"

// serviceStopWait bounds how long a stop request waits for the gateway to finish (the service manager's wait hint).
const serviceStopWait = 20 * time.Second

// runAsService runs the gateway under the service manager when the process was started by it. It reports false when
// the process is not a service (started by hand), and the exit code otherwise.
func runAsService() (bool, int) {
	in, err := svc.IsWindowsService()
	if err != nil || !in {
		return false, 0
	}
	if el, err := eventlog.Open(serviceName); err == nil {
		defer el.Close()
		logOutput = &eventWriter{el: el}
	} else {
		// the source is registered by the installer; without it there is nowhere to write
		logOutput = io.Discard
	}
	if err := ipc.HardenProcess(); err != nil {
		fmt.Fprintf(logOutput, "level=WARN msg=\"cannot restrict the process\" err=%q\n", err.Error())
	}
	s := &gatewayService{}
	if err := svc.Run(serviceName, s); err != nil {
		fmt.Fprintf(logOutput, "level=ERROR msg=\"service failed\" err=%q\n", err.Error())
		return true, 1
	}
	return true, s.code
}

// checkLocalPath refuses a path that leads, or could lead, off this computer: a share, a device path, or a link or
// junction on the way. An administrator who opened it would sign in there. For paths that the service's account chose.
func checkLocalPath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	vol := filepath.VolumeName(abs)
	if len(vol) != 2 || vol[1] != ':' {
		return fmt.Errorf("%s is not on a drive of this computer", path)
	}
	root, err := windows.UTF16PtrFromString(vol + `\`)
	if err != nil {
		return err
	}
	if t := windows.GetDriveType(root); t != windows.DRIVE_FIXED && t != windows.DRIVE_REMOVABLE {
		return fmt.Errorf("%s is not on a drive of this computer", path)
	}
	at := vol + `\`
	for _, part := range strings.Split(strings.TrimPrefix(abs, at), `\`) {
		at = filepath.Join(at, part)
		fi, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // opening it says so
		}
		if err != nil {
			return err
		}
		if fi.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
			return fmt.Errorf("%s goes through the link %s", path, at)
		}
	}
	return nil
}

type gatewayService struct {
	code int
}

// Execute runs the gateway until it exits or the service manager asks it to stop.
func (g *gatewayService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	baseContext = func() context.Context { return ctx }
	done := make(chan int, 1)
	go func() { done <- runGateway() }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case code := <-done:
			return g.exit(code)
		case r := <-req:
			switch r.Cmd {
			case svc.Interrogate:
				status <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending, WaitHint: uint32(serviceStopWait / time.Millisecond)}
				cancel()
				select {
				case code := <-done:
					return g.exit(code)
				case <-time.After(serviceStopWait):
					g.code = 1
					return true, 1
				}
			}
		}
	}
}

// exit reports the gateway's exit code to the service manager: 0 is a normal stop, anything else (including 75, a
// restart) is a service-specific error, which lets the recovery actions start the service again.
func (g *gatewayService) exit(code int) (bool, uint32) {
	g.code = code
	if code == 0 {
		return false, 0
	}
	return true, uint32(code)
}

// eventWriter writes each log record (one Write call of the text handler) to the Event Log, at the level of the
// record's level= attribute. The records carry only what the gateway logs elsewhere (key=value, never secrets).
type eventWriter struct {
	el *eventlog.Log
}

// eventID is the event ID of all records (the message is the whole record).
const eventID = 1

func (w *eventWriter) Write(p []byte) (int, error) {
	msg := string(bytes.TrimRight(p, "\r\n"))
	var err error
	switch {
	case bytes.Contains(p, []byte("level=ERROR")):
		err = w.el.Error(eventID, msg)
	case bytes.Contains(p, []byte("level=WARN")):
		err = w.el.Warning(eventID, msg)
	default:
		err = w.el.Info(eventID, msg)
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// runServiceLayout creates the service layout (%ProgramData%\y2-remote\gateway, decision D16) with its DACL, or checks
// an existing one. The installer runs it as an elevated administrator before the service is started: the service's
// own account may not create it.
func runServiceLayout(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "Usage: gateway service-layout")
		fmt.Fprintln(os.Stderr, "Creates (as an elevated administrator) or checks the service layout "+safefile.ServiceRoot()+".")
		return 2
	}
	root := safefile.ServiceRoot()
	if err := safefile.EnsureServiceDir(root); err != nil {
		fmt.Fprintln(os.Stderr, "service layout:", err)
		return 1
	}
	fmt.Println("service layout ready:", root)
	return 0
}
