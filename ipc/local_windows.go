//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows"
)

// The gateway's local endpoints on Windows (docs/PLATFORMS.md section 3):
//
//   - helper: the gateway connects to the helper's named pipe (DialPipe) and checks the server process: the expected
//     account (a personal account for the user helper, SYSTEM for the secure helper), the active console session,
//     and an executable inside the gateway's own installation directory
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
//   - a helper pipe name (PipeName) of the active console session: the pipe must be owned by a personal account (role
//     user; isPersonalAccountSID) or SYSTEM (role secure), and the server process must run in that session from an
//     executable in the directory of the gateway's own executable (the installation directory, writable only by
//     administrators). The gateway service may not ask which user is signed in to the session, so the user helper is
//     recognised by its session and executable; a person at the console who starts the helper's executable as another
//     account in the console session is not told apart (an accepted limit)
//   - anything else is a same-user endpoint (Dial): a helper started by hand as the same user as the gateway, as on
//     Unix (development and tests)
//
// While no session is attached to the console (a session switch), and for any session other than the console's (for
// example a Remote Desktop session), nothing is accepted.
func DialHelper(addr string) (net.Conn, error) {
	session, role, ok, err := resolveHelperAddr(addr, windows.WTSGetActiveConsoleSessionId)
	if err != nil {
		return nil, err
	}
	if !ok {
		return Dial(addr)
	}
	if err := checkConsoleSession(session, windows.WTSGetActiveConsoleSessionId()); err != nil {
		return nil, err
	}
	name, err := PipeName(session, role)
	if err != nil {
		return nil, err
	}
	want := PipeServerCheck{Session: session}
	if role == PipeRoleSecure {
		want.User, err = windows.CreateWellKnownSid(windows.WinLocalSystemSid)
		if err != nil {
			return nil, err
		}
	} else {
		want.AnyPerson = true
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("cannot determine the installation directory: %w", err)
	}
	want.InstallDir = filepath.Dir(exe)
	c, err := DialPipe(name, want, helperDialTimeout)
	if err != nil {
		return nil, err
	}
	// The console may have switched to another session while connecting
	if err := checkConsoleSession(session, windows.WTSGetActiveConsoleSessionId()); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}
