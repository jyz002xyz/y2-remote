//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"unsafe"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

// The admin pipe of the gateway when it runs as its Windows service (docs/PLATFORMS.md section 3).
//
// The service account (NT SERVICE\y2-remote-gateway) is not a person, so "the same user" of the Unix admin socket
// becomes: an elevated administrator, or the user signed in to the console session. Concretely:
//
//   - the pipe is ServiceAdminPipe, created with FILE_FLAG_FIRST_PIPE_INSTANCE (refused if the name exists),
//     PIPE_REJECT_REMOTE_CLIENTS and a protected DACL: network logons denied; SYSTEM and the service account full
//     access; Administrators and the console session's user read and write. The DACL is built again for every
//     instance, because the console user changes with sign-ins
//   - Accept identifies the client by impersonating it at the identification level (the client opens the pipe with
//     SECURITY_IDENTIFICATION, so the gateway can read its token but cannot act as it) and lets it through only if
//     the token has the Administrators group enabled (an elevated administrator), or if its user is the user of the
//     active console session (WTSGetActiveConsoleSessionId and WTSQuerySessionInformation) and the token belongs to
//     that session. INTERACTIVE (every interactive logon, including Remote Desktop sessions of other users) is not
//     enough
//   - the client (y2-remotectl) accepts the server only if the pipe object is owned by the service account: a pipe
//     created first by another account (squatting) has that account as its owner, and only the service itself
//     creates objects owned by NT SERVICE\y2-remote-gateway
//
// A standard user signed in at the console can therefore get enrollment tokens; this is intended (the person at the
// console is the owner of the machine in the supported setups).

// ServiceAdminPipe is the admin pipe of the gateway service.
const ServiceAdminPipe = `\\.\pipe\y2-remote-admin`

// gatewayServiceSID is the SID of NT SERVICE\y2-remote-gateway.
func gatewayServiceSID() (*windows.SID, error) { return winacl.ServiceSID(safefile.GatewayServiceName) }

// isGatewayService reports whether this process runs as the gateway service's account.
func isGatewayService() bool {
	self, err := currentUserSID()
	if err != nil {
		return false
	}
	svc, err := gatewayServiceSID()
	return err == nil && self.Equals(svc)
}

// serviceInstalled reports whether the Windows service name exists (any user may ask the service manager this).
func serviceInstalled(name string) bool {
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return false
	}
	defer windows.CloseServiceHandle(m)
	n, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	s, err := windows.OpenService(m, n, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false
	}
	windows.CloseServiceHandle(s)
	return true
}

// useServiceAdminPipe reports whether the admin endpoint is the service's pipe: in the service itself, and in a client
// on a machine where the gateway service is installed.
func useServiceAdminPipe() bool {
	return isGatewayService() || serviceInstalled(safefile.GatewayServiceName)
}

// consoleUser returns the active console session and the SID of the user signed in to it (nil if nobody is).
func consoleUser() (uint32, *windows.SID) {
	s := windows.WTSGetActiveConsoleSessionId()
	if s == noConsoleSession {
		return s, nil
	}
	sid, err := sessionUserSID(s)
	if err != nil {
		return s, nil
	}
	return s, sid
}

// serviceAdminSDDL returns the security descriptor of the next instance of the service admin pipe for the server
// account self and the current console user (none if nobody is signed in to the console).
func serviceAdminSDDL(self *windows.SID, console *windows.SID) string {
	s := "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;" + self.String() + ")(A;;GRGW;;;BA)"
	if console != nil {
		s += "(A;;GRGW;;;" + console.String() + ")"
	}
	return s
}

var procImpersonateNamedPipeClient = windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")

// pipeClientToken returns the token of the client connected to the server end h, obtained by impersonating it (the
// thread is locked and reverted before returning).
func pipeClientToken(h windows.Handle) (windows.Token, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := procImpersonateNamedPipeClient.Find(); err != nil {
		return 0, err
	}
	if r, _, e := procImpersonateNamedPipeClient.Call(uintptr(h)); r == 0 {
		if e == nil || errors.Is(e, windows.ERROR_SUCCESS) {
			e = errors.New("ImpersonateNamedPipeClient failed")
		}
		return 0, e
	}
	var tok windows.Token
	err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &tok)
	if rerr := windows.RevertToSelf(); rerr != nil {
		// The thread would keep the client's identity: never let it run anything else
		panic("ipc: RevertToSelf failed: " + rerr.Error())
	}
	if err != nil {
		return 0, err
	}
	return tok, nil
}

// tokenSession returns the Windows session of token t.
func tokenSession(t windows.Token) (uint32, error) {
	var s, n uint32
	if err := windows.GetTokenInformation(t, windows.TokenSessionId, (*byte)(unsafe.Pointer(&s)), 4, &n); err != nil {
		return 0, err
	}
	return s, nil
}

// adminClientAllowed is the decision of checkServiceAdminClient, apart from reading the token (for tests).
func adminClientAllowed(elevatedAdmin bool, user *windows.SID, session uint32, consoleSession uint32, console *windows.SID) error {
	if elevatedAdmin {
		return nil
	}
	if console == nil || consoleSession == noConsoleSession {
		return fmt.Errorf("%w: not an elevated administrator, and nobody is signed in to the console", ErrPipePeer)
	}
	if !user.Equals(console) {
		return fmt.Errorf("%w: %s is neither an elevated administrator nor the console user", ErrPipePeer, user.String())
	}
	if session != consoleSession {
		return fmt.Errorf("%w: the console user connected from session %d, not from the console session %d", ErrPipePeer, session, consoleSession)
	}
	return nil
}

// checkServiceAdminClient decides about a client of the service admin pipe (see the comment at the top).
func checkServiceAdminClient(h windows.Handle) error {
	tok, err := pipeClientToken(h)
	if err != nil {
		return fmt.Errorf("%w: cannot identify the client: %v", ErrPipePeer, err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's user: %v", ErrPipePeer, err)
	}
	admin, err := winacl.TokenIsMember(tok, winacl.SIDAdministrators)
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's groups: %v", ErrPipePeer, err)
	}
	session, err := tokenSession(tok)
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's session: %v", ErrPipePeer, err)
	}
	cs, console := consoleUser()
	return adminClientAllowed(admin, tu.User.Sid, session, cs, console)
}

// listenServiceAdmin creates the service admin pipe (see the comment at the top).
func listenServiceAdmin() (*PipeListener, error) {
	self, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	sddl := func() (string, error) {
		_, console := consoleUser()
		return serviceAdminSDDL(self, console), nil
	}
	first, _ := sddl()
	l, err := newPipeListener(ServiceAdminPipe, first, nil)
	if err != nil {
		return nil, err
	}
	l.sddl = sddl
	l.check = checkServiceAdminClient
	return l, nil
}

// serviceAdminOwner is the owner the client expects of the service admin pipe (a variable so that tests, which do not
// run as the service, can expect their own default owner).
var serviceAdminOwner = gatewayServiceSID

// dialServiceAdmin connects to the service admin pipe and checks that the pipe belongs to the gateway service.
func dialServiceAdmin() (net.Conn, error) {
	return dialPipeChecked(ServiceAdminPipe, sameUserDialTimeout, sameUserNotFoundWait, checkServiceAdminServer)
}

// checkServiceAdminServer checks the client end h of the service admin pipe: the pipe object must be owned by the
// gateway service's account.
func checkServiceAdminServer(h windows.Handle) error {
	if _, err := pipeServerPID(h); err != nil {
		return err
	}
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("%w: cannot read the owner of the pipe: %v", ErrPipePeer, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return fmt.Errorf("%w: the pipe has no owner", ErrPipePeer)
	}
	svc, err := serviceAdminOwner()
	if err != nil {
		return err
	}
	if !owner.Equals(svc) {
		return fmt.Errorf("%w: the admin pipe is owned by %s, not by the gateway service", ErrPipePeer, owner.String())
	}
	return nil
}
