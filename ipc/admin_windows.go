//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"runtime"

	"github.com/jyz002xyz/y2-remote/ipc/internal/winacl"
	"github.com/jyz002xyz/y2-remote/ipc/safefile"
	"golang.org/x/sys/windows"
)

// The admin pipe of the gateway when it runs as its Windows service (docs/PLATFORMS.md section 3).
//
// The service account (NT SERVICE\y2-remote-gateway) is not a person, so "the same user" of the Unix admin socket
// becomes an elevated administrator. Concretely:
//
//   - the pipe is ServiceAdminPipe, created with FILE_FLAG_FIRST_PIPE_INSTANCE (refused if the name exists),
//     PIPE_REJECT_REMOTE_CLIENTS and a protected DACL: network logons denied; SYSTEM and the service account full
//     access; Administrators pipeClientAccess (read and write, not creating server ends). A program that was not
//     elevated has the Administrators group for denying only, so it cannot open the pipe
//   - Accept checks the same on the client's token, which it reads by impersonating the client at the identification
//     level (the client opens the pipe with SECURITY_IDENTIFICATION, so the gateway can read its token but cannot act
//     as it): the Administrators group must be enabled
//   - the client (y2-remotectl) accepts the server only if the pipe object is owned by the service account: a pipe
//     created first by another account (squatting) has that account as its owner, and only the service itself
//     creates objects owned by NT SERVICE\y2-remote-gateway
//
// The pipe registers passkeys, and who has a passkey can operate the lock screen and UAC prompts: managing the gateway
// is a matter for an administrator.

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

// serviceAdminSDDL returns the security descriptor of the service admin pipe for the server account self.
func serviceAdminSDDL(self *windows.SID) string {
	return fmt.Sprintf("D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;%s)(A;;%#x;;;BA)", self.String(), pipeClientAccess)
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

// checkServiceAdminClient decides about a client of the service admin pipe (see the comment at the top).
func checkServiceAdminClient(h windows.Handle) error {
	tok, err := pipeClientToken(h)
	if err != nil {
		return fmt.Errorf("%w: cannot identify the client: %v", ErrPipePeer, err)
	}
	defer tok.Close()
	admin, err := winacl.TokenIsMember(tok, winacl.SIDAdministrators)
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's groups: %v", ErrPipePeer, err)
	}
	if !admin {
		return fmt.Errorf("%w: not an elevated administrator", ErrPipePeer)
	}
	return nil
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
	if err != nil && !errors.Is(err, ErrPipeTaken) {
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
