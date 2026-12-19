//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The gateway's local endpoints on Windows (docs/PLATFORMS.md section 3):
//
//   - helper: the gateway connects to the helper's named pipe (DialPipe) and checks the server process: the expected
//     account (the console user for the user helper, SYSTEM for the secure helper), the expected session, and an
//     executable inside the gateway's own installation directory
//   - admin: the gateway creates its admin pipe (AdminPipeName) with a DACL for its own user only; both ends check that
//     the other end runs as the same user (the rule of the Unix admin socket)
//
// Listen, AcceptChecked and Dial have the same names and use as on Unix (socket.go), with same-user pipes in place of
// Unix sockets (see local_pipes.go), so code and tests that use them build on every operating system.

const (
	// helperDialTimeout bounds the wait for a free instance of a helper pipe (the gateway retries anyway)
	helperDialTimeout = 2 * time.Second
	// sameUserDialTimeout bounds the wait for a same-user pipe (its single instance serves one connection at a time)
	sameUserDialTimeout = 5 * time.Second
	// sameUserNotFoundWait bounds the wait for a same-user pipe that does not exist: the listener re-creates its
	// instance within pipeBusyRetry after a connection closes; longer means nobody listens (the gateway is not running)
	sameUserNotFoundWait = 4 * pipeBusyRetry
)

// DefaultSocketPath returns the default helper address on Windows: HelperAuto (the user helper of the active console
// session). If XDG_RUNTIME_DIR is set (tests, development), it is $XDG_RUNTIME_DIR\y2-remote\helper.sock as on Unix,
// which stands for a same-user pipe (see DialHelper).
func DefaultSocketPath() (string, error) {
	GuardDefaultPath("helper pipe")
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "y2-remote", "helper.sock"), nil
	}
	return HelperAuto, nil
}

// DefaultAdminSocketPath returns the admin pipe: ServiceAdminPipe in the gateway service and on a machine where the
// service is installed (admin_windows.go), otherwise the admin pipe of the current user (AdminPipeName, a gateway run
// by hand). If XDG_RUNTIME_DIR is set (tests, development), it is $XDG_RUNTIME_DIR\y2-remote\admin.sock as on Unix,
// which stands for another same-user pipe, so that tests never reach the admin pipe of a running gateway.
func DefaultAdminSocketPath() (string, error) {
	GuardDefaultPath("admin pipe")
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "y2-remote", "admin.sock"), nil
	}
	if useServiceAdminPipe() {
		return ServiceAdminPipe, nil
	}
	sid, err := currentUserSID()
	if err != nil {
		return "", err
	}
	return AdminPipeName(sid.String())
}

// currentUserSID returns the token user of this process.
func currentUserSID() (*windows.SID, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("cannot read the current user: %w", err)
	}
	return tu.User.Sid.Copy()
}

// sameUserPipe returns the pipe name for the same-user endpoint path and the current user.
func sameUserPipe(path string) (string, *windows.SID, error) {
	self, err := currentUserSID()
	if err != nil {
		return "", nil, err
	}
	name, err := localPipeName(self.String(), path)
	if err != nil {
		return "", nil, err
	}
	return name, self, nil
}

// Listen creates the same-user pipe for path (a same-user pipe name of the current user, or a filesystem-style path
// that stands for one) and claims it at once (FILE_FLAG_FIRST_PIPE_INSTANCE: it fails if the name is taken, as Listen
// on Unix fails if another process listens). Accept (and AcceptChecked) let through only clients that run as the
// current user.
func Listen(path string) (*PipeListener, error) {
	name, self, err := sameUserPipe(path)
	if err != nil {
		return nil, err
	}
	sddl, err := UserPipeSDDL(self.String())
	if err != nil {
		return nil, err
	}
	return newPipeListener(name, sddl, self)
}

// AcceptChecked accepts a connection on l. A client that does not run as the allowed user is disconnected and an error
// wrapping ErrPipePeer is returned.
func AcceptChecked(l *PipeListener) (net.Conn, error) { return l.Accept() }

// Dial connects to the same-user pipe for path and checks that the server process runs as the current user.
func Dial(path string) (net.Conn, error) {
	name, self, err := sameUserPipe(path)
	if err != nil {
		return nil, err
	}
	return dialPipeChecked(name, sameUserDialTimeout, sameUserNotFoundWait, func(h windows.Handle) error {
		pid, err := pipeServerPID(h)
		if err != nil {
			return err
		}
		return checkProcessUser(pid, self)
	})
}

// ListenSameUser is Listen with a net.Listener result (the gateway's admin endpoint).
// ServiceAdminPipe is the gateway service's admin pipe, with its own rules (admin_windows.go).
func ListenSameUser(path string) (net.Listener, error) {
	if path == ServiceAdminPipe {
		return listenServiceAdmin()
	}
	l, err := Listen(path)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// AcceptSameUser accepts a connection on a listener from ListenSameUser (AcceptChecked).
func AcceptSameUser(l net.Listener) (net.Conn, error) {
	pl, ok := l.(*PipeListener)
	if !ok {
		return nil, fmt.Errorf("ipc: %T is not a listener from ListenSameUser", l)
	}
	return AcceptChecked(pl)
}

// DialSameUser is Dial (the client side of the admin endpoint); for ServiceAdminPipe it checks that the pipe belongs
// to the gateway service instead (admin_windows.go).
func DialSameUser(path string) (net.Conn, error) {
	if path == ServiceAdminPipe {
		return dialServiceAdmin()
	}
	return Dial(path)
}

// IsPeerRejected reports whether err from AcceptSameUser means that a client was turned away (as opposed to a failing
// listener).
func IsPeerRejected(err error) bool { return errors.Is(err, ErrPipePeer) || errors.Is(err, ErrPeerUID) }

// DialHelper connects the gateway to a helper. addr is one of:
//
//   - HelperAuto: the user helper of the active console session
//   - a helper pipe name (PipeName): the server process must run as the console session's user (role user) or SYSTEM
//     (role secure), in that session, from an executable in the directory of the gateway's own executable (the
//     installation directory, writable only by administrators)
//   - anything else is a same-user endpoint (Dial): a helper started by hand as the same user as the gateway, as on
//     Unix (development and tests)
func DialHelper(addr string) (net.Conn, error) {
	session, role, ok, err := resolveHelperAddr(addr, windows.WTSGetActiveConsoleSessionId)
	if err != nil {
		return nil, err
	}
	if !ok {
		return Dial(addr)
	}
	name, err := PipeName(session, role)
	if err != nil {
		return nil, err
	}
	var user *windows.SID
	if role == PipeRoleSecure {
		user, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	} else {
		user, err = sessionUserSID(session)
	}
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cannot determine the installation directory: %w", err)
	}
	return DialPipe(name, PipeServerCheck{User: user, Session: session, InstallDir: filepath.Dir(exe)}, helperDialTimeout)
}

// WTS_INFO_CLASS values (wtsapi32.h).
const (
	wtsUserName   = 5
	wtsDomainName = 7
)

var procWTSQuerySessionInformationW = windows.NewLazySystemDLL("wtsapi32.dll").NewProc("WTSQuerySessionInformationW")

// sessionUserSID returns the SID of the user signed in to session (an error if nobody is signed in).
func sessionUserSID(session uint32) (*windows.SID, error) {
	user, err := wtsSessionString(session, wtsUserName)
	if err != nil {
		return nil, fmt.Errorf("cannot get the user of session %d: %w", session, err)
	}
	if user == "" {
		return nil, fmt.Errorf("nobody is signed in to session %d", session)
	}
	domain, err := wtsSessionString(session, wtsDomainName)
	if err != nil {
		return nil, fmt.Errorf("cannot get the domain of session %d: %w", session, err)
	}
	account := user
	if domain != "" {
		account = domain + `\` + user
	}
	sid, _, accType, err := windows.LookupSID("", account)
	if err != nil {
		return nil, fmt.Errorf("cannot look up the user of session %d: %w", session, err)
	}
	if accType != windows.SidTypeUser {
		return nil, fmt.Errorf("the account of session %d is not a user account (type %d)", session, accType)
	}
	return sid, nil
}

// wtsSessionString calls WTSQuerySessionInformationW on the local server for a string class.
func wtsSessionString(session, class uint32) (string, error) {
	if err := procWTSQuerySessionInformationW.Find(); err != nil {
		return "", err
	}
	var buf *uint16
	var n uint32
	r, _, e := procWTSQuerySessionInformationW.Call(0, uintptr(session), uintptr(class),
		uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		if e == nil || errors.Is(e, windows.ERROR_SUCCESS) {
			e = errors.New("WTSQuerySessionInformationW failed")
		}
		return "", e
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(buf)))
	return windows.UTF16PtrToString(buf), nil
}
