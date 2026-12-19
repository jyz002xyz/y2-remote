package netutil

import (
	"errors"
	"syscall"

	"golang.org/x/sys/windows"
)

// soExclusiveAddrUse is SO_EXCLUSIVEADDRUSE ((int)(~SO_REUSEADDR); not defined in golang.org/x/sys/windows).
const soExclusiveAddrUse = ^windows.SO_REUSEADDR

// control sets SO_EXCLUSIVEADDRUSE before bind, so that no other socket can bind the same address and port while the
// gateway holds it.
func control(_, _ string, c syscall.RawConn) error {
	var serr error
	if err := c.Control(func(fd uintptr) {
		serr = windows.SetsockoptInt(windows.Handle(fd), windows.SOL_SOCKET, soExclusiveAddrUse, 1)
	}); err != nil {
		return err
	}
	return serr
}

// IsAddrInUse reports whether err means that the address and port are taken by another socket. WSAEACCES is what
// bind returns when another socket holds the port exclusively (or the port is in a range reserved by the system).
func IsAddrInUse(err error) bool {
	return errors.Is(err, windows.WSAEADDRINUSE) || errors.Is(err, windows.WSAEACCES)
}

// IsAddrUnavailable reports whether err means that the address (or its family, such as IPv6) is not available on this
// machine.
func IsAddrUnavailable(err error) bool {
	return errors.Is(err, windows.WSAEADDRNOTAVAIL) || errors.Is(err, windows.WSAEAFNOSUPPORT)
}
