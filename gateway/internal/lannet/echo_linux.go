package lannet

import (
	"bytes"
	"crypto/rand"
	"net/netip"
	"time"

	"golang.org/x/sys/unix"
)

// echo sends a ping to an address on an interface and reports whether the answer came in time. It needs no privileges
// where the system allows ping sockets (net.ipv4.ping_group_range); elsewhere it returns false.
func echo(index int, to netip.Addr, wait time.Duration) bool {
	domain, proto, request, reply := unix.AF_INET, unix.IPPROTO_ICMP, byte(8), byte(0)
	var sa unix.Sockaddr
	if to.Is4() {
		sa = &unix.SockaddrInet4{Addr: to.As4()}
	} else {
		domain, proto, request, reply = unix.AF_INET6, unix.IPPROTO_ICMPV6, 128, 129
		sa = &unix.SockaddrInet6{Addr: to.As16(), ZoneId: uint32(index)}
	}
	fd, err := unix.Socket(domain, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, proto)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_BINDTOIFINDEX, index); err != nil {
		return false
	}
	// Type, code, checksum, identifier (both filled in by the kernel), sequence number, and data that only an answer
	// to this very packet can contain
	p := make([]byte, 8+16)
	p[0] = request
	_, _ = rand.Read(p[8:])
	if err := unix.Sendto(fd, p, 0, sa); err != nil {
		return false
	}
	end := time.Now().Add(wait)
	buf := make([]byte, 128)
	for {
		left := time.Until(end)
		if left <= 0 {
			return false
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(left.Milliseconds())+1)
		if err != nil && err != unix.EINTR {
			return false
		}
		if n <= 0 {
			continue
		}
		n, from, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			if err == unix.EAGAIN || err == unix.EINTR {
				continue
			}
			return false
		}
		if n == len(p) && buf[0] == reply && bytes.Equal(buf[8:n], p[8:]) && sender(from) == to.WithZone("") {
			return true
		}
	}
}

func sender(sa unix.Sockaddr) netip.Addr {
	switch a := sa.(type) {
	case *unix.SockaddrInet4:
		return netip.AddrFrom4(a.Addr)
	case *unix.SockaddrInet6:
		return netip.AddrFrom16(a.Addr)
	}
	return netip.Addr{}
}
