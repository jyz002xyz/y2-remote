//go:build linux || darwin

package ipc

import (
	"errors"
	"fmt"
	"net"
)

// The functions below are the operating-system-neutral endpoints the gateway uses: Unix sockets with a peer UID check
// here, named pipes with token checks on Windows (local_windows.go).

// ListenSameUser listens on the local endpoint path (Listen: directory 0700, socket 0600). Connections must be
// accepted with AcceptSameUser.
func ListenSameUser(path string) (net.Listener, error) {
	l, err := Listen(path)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// AcceptSameUser accepts a connection on a listener from ListenSameUser and checks that the peer runs as the same user
// (AcceptChecked). On a mismatch it closes the connection and returns an error.
func AcceptSameUser(l net.Listener) (net.Conn, error) {
	ul, ok := l.(*net.UnixListener)
	if !ok {
		return nil, fmt.Errorf("ipc: %T is not a listener from ListenSameUser", l)
	}
	c, err := AcceptChecked(ul)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// DialSameUser connects to the local endpoint path and checks that the listener runs as the same user (Dial).
func DialSameUser(path string) (net.Conn, error) {
	c, err := Dial(path)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// IsPeerRejected reports whether err from AcceptSameUser means that a peer was turned away (as opposed to a failing
// listener).
func IsPeerRejected(err error) bool { return errors.Is(err, ErrPeerUID) }

// DialHelper connects the gateway to the helper at addr (a socket path here) and checks that it runs as the same user.
func DialHelper(addr string) (net.Conn, error) { return DialSameUser(addr) }
