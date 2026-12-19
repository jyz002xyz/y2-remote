//go:build linux || darwin

package netutil

import (
	"errors"
	"syscall"
)

// control leaves Go's default socket options alone.
var control func(network, address string, c syscall.RawConn) error

// IsAddrInUse reports whether err means that the address and port are taken by another socket.
func IsAddrInUse(err error) bool { return errors.Is(err, syscall.EADDRINUSE) }

// IsAddrUnavailable reports whether err means that the address (or its family, such as IPv6) is not available on this
// machine.
func IsAddrUnavailable(err error) bool {
	return errors.Is(err, syscall.EADDRNOTAVAIL) || errors.Is(err, syscall.EAFNOSUPPORT)
}
