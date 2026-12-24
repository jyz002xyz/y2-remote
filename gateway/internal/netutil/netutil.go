// Package netutil opens the gateway's listening sockets the same way on every operating system and classifies the
// errors that differ between them.
//
// On Linux and macOS, Go sets SO_REUSEADDR on listening TCP sockets, which there only allows binding over sockets in
// TIME_WAIT; another process still cannot bind a port the gateway holds. On Windows SO_REUSEADDR means something else
// (it lets a second socket take over the port), and Go does not set it, but a socket that asks for SO_REUSEADDR could
// still share a port the gateway holds unless the gateway's socket is exclusive. So on Windows every listening socket
// (HTTP and ICE, TCP and UDP) gets SO_EXCLUSIVEADDRUSE (docs/HELPER-WINDOWS.md section 9, SR-01).
package netutil

import (
	"context"
	"net"
)

// ListenConfig returns the configuration for the gateway's listening sockets (see the package comment).
func ListenConfig() *net.ListenConfig { return &net.ListenConfig{Control: control} }

// Listen opens a TCP listener with ListenConfig. On a Tailscale address it accepts only peers with a Tailscale address
// (this machine's own included).
func Listen(network, addr string) (net.Listener, error) {
	l, err := ListenConfig().Listen(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	if a, ok := l.Addr().(*net.TCPAddr); ok && IsTailnet(a.IP) {
		return &filterListener{Listener: l, f: &peerFilter{allow: isTailnetAddr}}, nil
	}
	return l, nil
}

// ListenPacket opens a UDP socket with ListenConfig, with the same rule for peers as Listen.
func ListenPacket(network, addr string) (net.PacketConn, error) {
	c, err := ListenConfig().ListenPacket(context.Background(), network, addr)
	if err != nil {
		return nil, err
	}
	if u, ok := c.(*net.UDPConn); ok && IsTailnet(u.LocalAddr().(*net.UDPAddr).IP) {
		return &filterPacketConn{UDPConn: u, f: &peerFilter{allow: isTailnetAddr}}, nil
	}
	return c, nil
}
