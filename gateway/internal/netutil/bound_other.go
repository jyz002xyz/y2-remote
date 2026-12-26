//go:build !linux

package netutil

import (
	"errors"
	"net"
	"syscall"
)

// boundConfig refuses: binding to an interface is implemented on Linux only.
func boundConfig(int) *net.ListenConfig {
	return &net.ListenConfig{Control: func(string, string, syscall.RawConn) error { return errors.ErrUnsupported }}
}
