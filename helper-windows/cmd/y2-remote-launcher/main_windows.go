//go:build windows

// y2-remote-launcher is the launcher service (LocalSystem; docs/HELPER-WINDOWS.md sections 1 and 6, D6). It only
// follows the console session and keeps the two helpers of that session running with fixed command lines from its own
// installation directory:
//   - the user helper as the signed-in user (WTSQueryUserToken), on winsta0\default
//   - the secure helper as SYSTEM in the console session, with a restricted token (CreateRestrictedToken
//     DISABLE_MAX_PRIVILEGE: every privilege except SeChangeNotifyPrivilege removed), on winsta0\winlogon
//
// Both run in a job object that kills them when the launcher's handle closes and allows at most two active processes
// (the helper and its y2-wincap child). The launcher has no pipe, no socket and reads no configuration.
//
// Compile-only for now: everything here must be checked in the test VM (see the checklist in the report).
// TODO: log to the Windows Event Log (svc/eventlog) instead of standard error.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/launcher"
)

const serviceName = "y2-remote-launcher"

var (
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = advapi32.NewProc("CreateRestrictedToken")
)

const (
	disableMaxPrivilege = 0x1
	// jobMemoryLimit bounds the memory of a helper and its y2-wincap child together
	jobMemoryLimit = 2 << 30
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	inService, err := svc.IsWindowsService()
	if err != nil || !inService {
		fmt.Fprintln(os.Stderr, "y2-remote-launcher runs only as a Windows service (installed by the y2-remote installer)")
		os.Exit(2)
	}
	exe, err := os.Executable()
	if err != nil {
		log.Error("cannot locate the installation directory", "err", err)
		os.Exit(1)
	}
	sp := &spawner{helper: filepath.Join(filepath.Dir(exe), "helper-windows.exe"), log: log}
	sup := &launcher.Supervisor{Spawner: sp, Log: log}
	if err := svc.Run(serviceName, &service{sup: sup, log: log}); err != nil {
		log.Error("service failed", "err", err)
		os.Exit(1)
	}
}

type service struct {
	sup *launcher.Supervisor
	log *slog.Logger
}

// Execute follows session changes until the service is stopped.
func (s *service) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	s.reconcile()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown | svc.AcceptSessionChange}
	for r := range req {
		switch r.Cmd {
		case svc.Interrogate:
			status <- r.CurrentStatus
		case svc.SessionChange:
			s.log.Info("session change", "event", r.EventType)
			s.reconcile()
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			s.sup.Stop()
			return false, 0
		}
	}
	return false, 0
}

// reconcile starts and stops helpers for the current console session.
func (s *service) reconcile() {
	console := windows.WTSGetActiveConsoleSessionId()
	signedIn := false
	if console != launcher.NoSession {
		var tok windows.Token
		if err := windows.WTSQueryUserToken(console, &tok); err == nil {
			signedIn = true
			tok.Close()
		}
	}
	s.sup.Reconcile(launcher.Desired(console, signedIn))
}

type spawner struct {
	helper string
	log    *slog.Logger
}

func (sp *spawner) Start(role string, session uint32) (launcher.Proc, error) {
	var tok windows.Token
	var desktop string
	var err error
	switch role {
	case launcher.RoleUser:
		tok, err = userToken(session)
		desktop = `winsta0\default`
	case launcher.RoleSecure:
		tok, err = secureToken(session)
		desktop = `winsta0\winlogon`
	default:
		return nil, fmt.Errorf("unknown role %q", role)
	}
	if err != nil {
		return nil, err
	}
	defer tok.Close()
	return startInJob(tok, sp.helper, launcher.CommandLine(sp.helper, role), desktop)
}

// userToken returns a primary token of the user signed in to session.
func userToken(session uint32) (windows.Token, error) {
	var imp windows.Token
	if err := windows.WTSQueryUserToken(session, &imp); err != nil {
		return 0, fmt.Errorf("WTSQueryUserToken: %w", err)
	}
	defer imp.Close()
	var tok windows.Token
	if err := windows.DuplicateTokenEx(imp, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification,
		windows.TokenPrimary, &tok); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	return tok, nil
}

// secureToken returns the launcher's SYSTEM token with every privilege but SeChangeNotifyPrivilege removed, moved
// into session.
func secureToken(session uint32) (windows.Token, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &self); err != nil {
		return 0, fmt.Errorf("OpenProcessToken: %w", err)
	}
	defer self.Close()
	var dup windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification,
		windows.TokenPrimary, &dup); err != nil {
		return 0, fmt.Errorf("DuplicateTokenEx: %w", err)
	}
	defer dup.Close()
	var restricted windows.Token
	r, _, err := procCreateRestrictedToken.Call(uintptr(dup), disableMaxPrivilege, 0, 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&restricted)))
	if r == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", err)
	}
	if err := windows.SetTokenInformation(restricted, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)),
		uint32(unsafe.Sizeof(session))); err != nil {
		restricted.Close()
		return 0, fmt.Errorf("SetTokenInformation(TokenSessionId): %w", err)
	}
	return restricted, nil
}

// startInJob starts exe suspended with tok on desktop, puts it into a new job object and resumes it.
func startInJob(tok windows.Token, exe, cmdline, desktop string) (launcher.Proc, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("CreateJobObject: %w", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE |
		windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS | windows.JOB_OBJECT_LIMIT_JOB_MEMORY |
		windows.JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION
	info.BasicLimitInformation.ActiveProcessLimit = 2 // the helper and its y2-wincap child
	info.JobMemoryLimit = jobMemoryLimit
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	var env *uint16
	if err := windows.CreateEnvironmentBlock(&env, tok, false); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("CreateEnvironmentBlock: %w", err)
	}
	defer windows.DestroyEnvironmentBlock(env)
	exe16, _ := windows.UTF16PtrFromString(exe)
	cmd16, _ := windows.UTF16PtrFromString(cmdline)
	desk16, _ := windows.UTF16PtrFromString(desktop)
	dir16, _ := windows.UTF16PtrFromString(filepath.Dir(exe))
	si := windows.StartupInfo{Desktop: desk16}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, exe16, cmd16, nil, nil, false,
		windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW, env, dir16, &si, &pi); err != nil {
		windows.CloseHandle(job)
		return nil, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		windows.CloseHandle(pi.Thread)
		windows.CloseHandle(pi.Process)
		windows.CloseHandle(job)
		return nil, fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		windows.CloseHandle(pi.Thread)
		windows.CloseHandle(pi.Process)
		windows.CloseHandle(job) // kills the suspended process
		return nil, fmt.Errorf("ResumeThread: %w", err)
	}
	windows.CloseHandle(pi.Thread)
	p := &proc{process: pi.Process, job: job, done: make(chan struct{})}
	go p.wait()
	return p, nil
}

type proc struct {
	process windows.Handle
	job     windows.Handle
	done    chan struct{}
	once    sync.Once
}

func (p *proc) wait() {
	_, _ = windows.WaitForSingleObject(p.process, windows.INFINITE)
	p.close()
}

func (p *proc) close() {
	p.once.Do(func() {
		windows.CloseHandle(p.job) // kill-on-close: y2-wincap goes with it
		windows.CloseHandle(p.process)
		close(p.done)
	})
}

func (p *proc) Done() <-chan struct{} { return p.done }

func (p *proc) Kill() {
	_ = windows.TerminateJobObject(p.job, 1)
}
