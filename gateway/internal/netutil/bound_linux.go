package netutil

import (
	"net"
	"syscall"

	"golang.org/x/sys/unix"
)

// boundConfig binds sockets to the interface before they get their address: Linux also delivers packets for a local
// address that arrive on any other interface. This needs no privileges for a socket that is not bound yet.
func boundConfig(index int) *net.ListenConfig {
	return &net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_BINDTOIFINDEX, index)
		}); err != nil {
			return err
		}
		return serr
	}}
}
