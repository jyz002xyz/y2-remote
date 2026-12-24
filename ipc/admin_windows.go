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
//     access; Administrators and INTERACTIVE pipeClientAccess (read and write, not creating server ends).
//     INTERACTIVE only lets a client open the pipe: the
//     decision is made on its token at Accept (the service account may not ask which user is signed in to the console,
//     WTSQuerySessionInformation is denied to it, so the DACL cannot name that user)
//   - Accept identifies the client by impersonating it at the identification level (the client opens the pipe with
//     SECURITY_IDENTIFICATION, so the gateway can read its token but cannot act as it) and lets it through only if
//     the token has the Administrators group enabled (an elevated administrator), or if the token belongs to the
//     active console session (WTSGetActiveConsoleSessionId; nothing while no session is attached), is an interactive
//     logon (INTERACTIVE) that is not a Remote Desktop logon (REMOTE_INTERACTIVE_LOGON), and its user is a personal
//     account (isPersonalAccountSID). The person at the console is recognised by the session; one who starts a
//     client as another account in the console session (runas) is not told apart (an accepted limit)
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

// Logon-type groups of a token (well-known SIDs).
const (
	sidInteractive       = "S-1-5-4"
	sidRemoteInteractive = "S-1-5-14"
)

// serviceAdminSDDL returns the security descriptor of the service admin pipe for the server account self.
func serviceAdminSDDL(self *windows.SID) string {
	return fmt.Sprintf("D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;%s)(A;;%#x;;;BA)(A;;%#x;;;IU)", self.String(),
		pipeClientAccess, pipeClientAccess)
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
// interactive and remote are the INTERACTIVE and REMOTE_INTERACTIVE_LOGON groups of the token.
func adminClientAllowed(elevatedAdmin bool, user *windows.SID, session uint32, interactive, remote bool, consoleSession uint32) error {
	if elevatedAdmin {
		return nil
	}
	if err := checkConsoleSession(session, consoleSession); err != nil {
		return fmt.Errorf("%w: not an elevated administrator, and %v", ErrPipePeer, err)
	}
	if !interactive || remote {
		return fmt.Errorf("%w: not an elevated administrator, and not an interactive logon at the console", ErrPipePeer)
	}
	if user == nil || !isPersonalAccountSID(user.String()) {
		return fmt.Errorf("%w: not an elevated administrator, and not a personal account", ErrPipePeer)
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
	interactive, err := winacl.TokenIsMember(tok, sidInteractive)
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's groups: %v", ErrPipePeer, err)
	}
	remote, err := winacl.TokenIsMember(tok, sidRemoteInteractive)
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's groups: %v", ErrPipePeer, err)
	}
	return adminClientAllowed(admin, tu.User.Sid, session, interactive, remote, windows.WTSGetActiveConsoleSessionId())
}

// listenServiceAdmin creates the service admin pipe (see the comment at the top). If another program holds the name,
// the listener is returned all the same and Accept fails until the name is free: the gateway does not depend on the
// admin pipe, and a program must not be able to keep it from starting by taking the name.
func listenServiceAdmin() (*PipeListener, error) {
	self, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	l, err := newPipeListener(ServiceAdminPipe, serviceAdminSDDL(self), nil)
	if err != nil && (l == nil || !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_PIPE_BUSY)) {
		return nil, err
	}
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
	owner, err := pipeOwner(h)
	if err != nil {
		return err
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
