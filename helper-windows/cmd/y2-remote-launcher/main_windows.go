//go:build windows

// y2-remote-launcher is the launcher service (LocalSystem; docs/HELPER-WINDOWS.md sections 1 and 6, D6). It only
// follows the console session and keeps the two helpers of that session running with fixed command lines from its own
// installation directory:
//   - the user helper as the signed-in user (WTSQueryUserToken), on winsta0\default
//   - the secure helper as SYSTEM in the console session, with a restricted token (CreateRestrictedToken
//     DISABLE_MAX_PRIVILEGE: every privilege except SeChangeNotifyPrivilege removed), on winsta0\winlogon
//
// Both run in a job object that kills them when the launcher's handle closes and allows at most two active processes
// (the helper and its y2-wincap child). The launcher has no named pipe, no socket and reads no configuration (each
// helper's standard output and error is an anonymous pipe that only the launcher reads).
//
// Logs: the launcher's own records and each helper's standard error go to the Windows Event Log (Application, source
// y2-remote-helper, registered by the installer), one record per line, bounded per helper (internal/launcher Pump).
// Each record starts with "component=launcher" or "role=user|secure session=N".
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/launcher"
	"github.com/jyz002xyz/y2-remote/ipc"
)

const serviceName = "y2-remote-launcher"

// eventSource is the Event Log source of the launcher and the helpers.
const eventSource = "y2-remote-helper"

// eventID is the event ID of all records (the message is the whole record).
const eventID = 1

// eventSink writes one record to the Event Log (nil Log: nowhere to write).
type eventSink struct{ el *eventlog.Log }

func (s eventSink) write(line string, warn bool) {
	if s.el == nil {
		return
	}
	if warn {
		_ = s.el.Warning(eventID, line)
	} else {
		_ = s.el.Info(eventID, line)
	}
}

// recordWriter turns each slog text record of the launcher into one Event Log record.
type recordWriter struct{ sink eventSink }

func (w recordWriter) Write(p []byte) (int, error) {
	line := "component=launcher " + string(bytes.TrimRight(p, "\r\n"))
	w.sink.write(line, strings.Contains(line, "level=WARN") || strings.Contains(line, "level=ERROR"))
	return len(p), nil
}

var (
	advapi32                  = windows.NewLazySystemDLL("advapi32.dll")
	procCreateRestrictedToken = advapi32.NewProc("CreateRestrictedToken")
)

const (
	disableMaxPrivilege = 0x1
	// jobMemoryLimit bounds the memory of a helper and its y2-wincap child together
	jobMemoryLimit = 2 << 30
	// helperMitigations are the restrictions Windows applies to the helper process for as long as it runs
	// (PROCESS_CREATION_MITIGATION_POLICY_* in WinBase.h, each ALWAYS_ON)
	helperMitigations = 1<<32 | // EXTENSION_POINT_DISABLE: no window hooks or other legacy DLL injection
		1<<36 | // PROHIBIT_DYNAMIC_CODE: no new executable memory
		1<<44 | // BLOCK_NON_MICROSOFT_BINARIES: only DLLs signed by Microsoft are loaded
		1<<52 | // IMAGE_LOAD_NO_REMOTE: no DLLs from network shares
		1<<56 // IMAGE_LOAD_NO_LOW_LABEL: no DLLs written by low-integrity processes
)

func main() {
	inService, err := svc.IsWindowsService()
	if err != nil || !inService {
		fmt.Fprintln(os.Stderr, "y2-remote-launcher runs only as a Windows service (installed by the y2-remote installer)")
		os.Exit(2)
	}
	var sink eventSink
	var out io.Writer = io.Discard
	if el, err := eventlog.Open(eventSource); err == nil {
		defer el.Close()
		sink = eventSink{el: el}
		out = recordWriter{sink: sink}
	}
	log := slog.New(slog.NewTextHandler(out, nil))
	if err := ipc.HardenProcess(); err != nil {
		log.Warn("cannot restrict the process", "err", err)
	}
	exe, err := os.Executable()
	if err != nil {
		log.Error("cannot locate the installation directory", "err", err)
		os.Exit(1)
	}
	sp := &spawner{helper: filepath.Join(filepath.Dir(exe), "helper-windows.exe"), log: log, sink: sink}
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
			// Not when the session was locked or unlocked: other users can read the event log
			if r.EventType != windows.WTS_SESSION_LOCK && r.EventType != windows.WTS_SESSION_UNLOCK {
				s.log.Info("session change", "event", r.EventType)
			}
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
	sink   eventSink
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
	prefix := fmt.Sprintf("role=%s session=%d ", role, session)
	return startInJob(tok, sp.helper, launcher.CommandLine(sp.helper, role), desktop, func(r io.Reader) {
		launcher.Pump(r, prefix, sp.sink.write, time.Now)
	})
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

// stdPipe creates the pipe for a helper's standard output and error: the write end is inheritable (and is the only
// handle the helper inherits, see startInJob), the read end is not.
func stdPipe() (rd, wr windows.Handle, err error) {
	sa := windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(sa))
	if err := windows.CreatePipe(&rd, &wr, &sa, 0); err != nil {
		return 0, 0, fmt.Errorf("CreatePipe: %w", err)
	}
	if err := windows.SetHandleInformation(rd, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(wr)
		return 0, 0, fmt.Errorf("SetHandleInformation: %w", err)
	}
	return rd, wr, nil
}

// startInJob starts exe suspended with tok on desktop, puts it into a new job object and resumes it. Its standard
// output and error go to a pipe whose read end is passed to logs (run on its own goroutine until the helper ends).
func startInJob(tok windows.Token, exe, cmdline, desktop string, logs func(io.Reader)) (launcher.Proc, error) {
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
	rd, wr, err := stdPipe()
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	// Only the pipe's write end is inherited (PROC_THREAD_ATTRIBUTE_HANDLE_LIST), whatever else is inheritable
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(wr)
		windows.CloseHandle(job)
		return nil, fmt.Errorf("NewProcThreadAttributeList: %w", err)
	}
	defer attrs.Delete()
	inherit := []windows.Handle{wr}
	policy := uint64(helperMitigations)
	if err := errors.Join(
		attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&inherit[0]), unsafe.Sizeof(inherit[0])),
		attrs.Update(windows.PROC_THREAD_ATTRIBUTE_MITIGATION_POLICY, unsafe.Pointer(&policy), unsafe.Sizeof(policy)),
	); err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(wr)
		windows.CloseHandle(job)
		return nil, fmt.Errorf("UpdateProcThreadAttribute: %w", err)
	}
	exe16, _ := windows.UTF16PtrFromString(exe)
	cmd16, _ := windows.UTF16PtrFromString(cmdline)
	desk16, _ := windows.UTF16PtrFromString(desktop)
	dir16, _ := windows.UTF16PtrFromString(filepath.Dir(exe))
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Desktop = desk16
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdOutput, si.StdErr = wr, wr
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	err = windows.CreateProcessAsUser(tok, exe16, cmd16, nil, nil, true,
		windows.CREATE_SUSPENDED|windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW|windows.EXTENDED_STARTUPINFO_PRESENT,
		env, dir16, &si.StartupInfo, &pi)
	windows.CloseHandle(wr) // the helper has its own copy; the read end sees EOF when the helper (and its children) end
	if err != nil {
		windows.CloseHandle(rd)
		windows.CloseHandle(job)
		return nil, fmt.Errorf("CreateProcessAsUser: %w", err)
	}
	go func() {
		f := os.NewFile(uintptr(rd), "helper-output")
		defer f.Close()
		logs(f)
	}()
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

	mu     sync.Mutex
	closed bool // the handles are closed (another object may have the same handle values since)
}

func (p *proc) wait() {
	_, _ = windows.WaitForSingleObject(p.process, windows.INFINITE)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	windows.CloseHandle(p.job) // kill-on-close: y2-wincap goes with it
	windows.CloseHandle(p.process)
	close(p.done)
}

func (p *proc) Done() <-chan struct{} { return p.done }

func (p *proc) Kill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.closed {
		_ = windows.TerminateJobObject(p.job, 1)
	}
}
