//go:build linux || darwin

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultSocketPath returns the default socket path:
// $XDG_RUNTIME_DIR/y2-remote/helper.sock, or ~/.y2-remote/helper.sock if it is unset.
func DefaultSocketPath() (string, error) { return runtimePath("helper.sock") }

// DefaultAdminSocketPath returns the default path of the gateway's admin socket:
// $XDG_RUNTIME_DIR/y2-remote/admin.sock, or ~/.y2-remote/admin.sock if it is unset.
func DefaultAdminSocketPath() (string, error) { return runtimePath("admin.sock") }

func runtimePath(name string) (string, error) {
	GuardDefaultPath("socket path (" + name + ")")
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "y2-remote", name), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine the socket location: %w", err)
	}
	return filepath.Join(home, ".y2-remote", name), nil
}

// ensureDir prepares the socket directory with mode 0700 and checks that it is owned by us and is not a symlink.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory (symlinks are not allowed)", dir)
	}
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return err
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s is not owned by the current user (uid %d)", dir, st.Uid)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Listen creates a socket and listens on it (shared by the helper IPC and the gateway admin socket).
// The directory is 0700 and the socket 0600.
// If an existing socket answers (another process is running), it returns an error. A stale socket that
// does not answer is removed.
func Listen(path string) (*net.UnixListener, error) {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s is not a socket; not removing it", path)
		}
		if c, err := net.DialTimeout("unix", path, 500*time.Millisecond); err == nil {
			c.Close()
			return nil, fmt.Errorf("another process is already listening on %s", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	old := unix.Umask(0o177) // so the socket is 0600 from the moment it is created
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	unix.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Dial connects to the socket and checks that the peer (the listener) has the same UID as us.
func Dial(path string) (*net.UnixConn, error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := CheckPeerUID(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// AcceptChecked accepts a connection and checks that the peer has the same UID as us. On a mismatch it
// closes the connection and returns an error.
func AcceptChecked(l *net.UnixListener) (*net.UnixConn, error) {
	c, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	if err := CheckPeerUID(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// CheckPeerUID checks that the peer process has the same UID as us.
func CheckPeerUID(c *net.UnixConn) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var uid uint32
	var cerr error
	if err := rc.Control(func(fd uintptr) { uid, cerr = peerUID(int(fd)) }); err != nil {
		return err
	}
	if cerr != nil {
		return fmt.Errorf("cannot get peer credentials: %w", cerr)
	}
	if int(uid) != os.Getuid() {
		return fmt.Errorf("%w (peer %d, self %d)", ErrPeerUID, uid, os.Getuid())
	}
	return nil
}
