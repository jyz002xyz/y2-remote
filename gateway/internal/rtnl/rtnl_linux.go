// Package rtnl asks the Linux kernel about interfaces, routes and neighbors (rtnetlink). It only reads; none of it
// needs privileges. Answers that are cut short or malformed are errors: the callers decide from them whether to listen.
package rtnl

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Link is an interface.
type Link struct {
	Index   int
	Name    string
	Kind    string // "" for hardware, otherwise the kernel's word, such as wireguard, tun, bridge
	Type    uint16 // ARPHRD_*
	Up      bool   // set up by the administrator
	Carrier bool   // connected to something

	// CarrierChanges counts connections and disconnections. It also tells about short ones that the kernel reports to
	// nobody, and after which it still believes what it knew about the neighbors
	CarrierChanges uint32
}

// Links returns all interfaces.
func Links() ([]Link, error) {
	var out []Link
	err := dump(unix.RTM_GETLINK, unix.AF_UNSPEC, unix.RTM_NEWLINK, unix.SizeofIfInfomsg, func(h []byte, a map[uint16][]byte) error {
		ifi := (*unix.IfInfomsg)(unsafe.Pointer(&h[0]))
		info, err := parseAttrs(a[unix.IFLA_LINKINFO])
		if err != nil {
			return err
		}
		cc := a[unix.IFLA_CARRIER_CHANGES]
		if len(cc) != 4 {
			return errors.New("interface without a carrier count")
		}
		out = append(out, Link{CarrierChanges: binary.NativeEndian.Uint32(cc), Index: int(ifi.Index), Name: cString(a[unix.IFLA_IFNAME]), Kind: cString(info[unix.IFLA_INFO_KIND]),
			Type: ifi.Type, Up: ifi.Flags&unix.IFF_UP != 0, Carrier: ifi.Flags&unix.IFF_LOWER_UP != 0 && ifi.Flags&unix.IFF_RUNNING != 0})
		return nil
	})
	return out, err
}

// LinkByName returns the interface called name (nil if there is none).
func LinkByName(name string) (*Link, error) {
	ls, err := Links()
	if err != nil {
		return nil, err
	}
	for i := range ls {
		if ls[i].Name == name {
			return &ls[i], nil
		}
	}
	return nil, nil
}

// Addrs returns the addresses of an interface with their prefix lengths.
func Addrs(index int) ([]netip.Prefix, error) {
	i, err := net.InterfaceByIndex(index)
	if err != nil {
		return nil, err
	}
	as, err := i.Addrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, a := range as {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		bits, _ := n.Mask.Size()
		if ip = ip.Unmap(); ok {
			out = append(out, netip.PrefixFrom(ip, bits))
		}
	}
	return out, nil
}

// Routers returns the distinct gateways of the default routes through an interface, for the address family of like.
func Routers(index int, like netip.Addr) ([]netip.Addr, error) {
	var out []netip.Addr
	err := dump(unix.RTM_GETROUTE, family(like), unix.RTM_NEWROUTE, unix.SizeofRtMsg, func(h []byte, a map[uint16][]byte) error {
		rt := (*unix.RtMsg)(unsafe.Pointer(&h[0]))
		if rt.Dst_len != 0 || rt.Type != unix.RTN_UNICAST {
			return nil
		}
		if _, ok := a[unix.RTA_MULTIPATH]; ok {
			return errors.New("default route with several next hops")
		}
		oif := a[unix.RTA_OIF]
		if len(oif) != 4 || int(binary.NativeEndian.Uint32(oif)) != index {
			return nil
		}
		gw, ok := netip.AddrFromSlice(a[unix.RTA_GATEWAY])
		if !ok {
			return nil // no router: the network is directly attached
		}
		for _, o := range out {
			if o == gw {
				return nil
			}
		}
		out = append(out, gw)
		return nil
	})
	return out, err
}

// Neighbor is what the kernel knows about the hardware address of an address.
type Neighbor struct {
	MAC       string // lower case, with colons
	Reachable bool   // confirmed recently enough for the kernel; it does not ask again
	// How long ago the neighbor last answered (time asleep does not count). The kernel also takes the word of local
	// programs for it: TCP that makes progress, and any program that sends with MSG_CONFIRM
	Confirmed time.Duration
	Updated   time.Duration // how long ago the state of the entry changed; confirming a reachable entry does not count
}

// NeighborOf looks up an address on an interface. It returns nil if there is no usable entry; entries that were set by
// hand are not usable, because they say nothing about what is on the network.
func NeighborOf(index int, addr netip.Addr) (*Neighbor, error) {
	var out *Neighbor
	err := dump(unix.RTM_GETNEIGH, family(addr), unix.RTM_NEWNEIGH, unix.SizeofNdMsg, func(h []byte, a map[uint16][]byte) error {
		nd := (*unix.NdMsg)(unsafe.Pointer(&h[0]))
		if int(nd.Ifindex) != index || nd.State&(unix.NUD_REACHABLE|unix.NUD_STALE|unix.NUD_DELAY|unix.NUD_PROBE) == 0 {
			return nil
		}
		dst, ok := netip.AddrFromSlice(a[unix.NDA_DST])
		if !ok || dst != addr.WithZone("") {
			return nil
		}
		mac, ci := a[unix.NDA_LLADDR], a[unix.NDA_CACHEINFO]
		if len(mac) != 6 || len(ci) < 12 {
			return errors.New("neighbor without a hardware address or times")
		}
		ago := func(b []byte) time.Duration { // in USER_HZ
			return time.Duration(binary.NativeEndian.Uint32(b)) * (time.Second / 100)
		}
		// struct nda_cacheinfo: confirmed, used, updated, refcnt
		out = &Neighbor{MAC: net.HardwareAddr(mac).String(), Reachable: nd.State&unix.NUD_REACHABLE != 0, Confirmed: ago(ci), Updated: ago(ci[8:])}
		return nil
	})
	return out, err
}

func family(a netip.Addr) int {
	if a.Is4() {
		return unix.AF_INET
	}
	return unix.AF_INET6
}

// dump asks for a list and calls f with the fixed header and the attributes of each message of type want.
func dump(req, family int, want uint16, header int, f func(h []byte, a map[uint16][]byte) error) error {
	rib, err := syscall.NetlinkRIB(req, family)
	if err != nil {
		return err
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return err
	}
	for i := range msgs {
		m := &msgs[i]
		if m.Header.Flags&unix.NLM_F_DUMP_INTR != 0 {
			return errors.New("the list changed while it was read")
		}
		if m.Header.Type != want {
			continue
		}
		if len(m.Data) < header {
			return errors.New("short netlink message")
		}
		a, err := parseAttrs(m.Data[header:])
		if err != nil {
			return err
		}
		if err := f(m.Data, a); err != nil {
			return err
		}
	}
	return nil
}

// parseAttrs splits a list of netlink attributes by type.
func parseAttrs(b []byte) (map[uint16][]byte, error) {
	out := map[uint16][]byte{}
	for len(b) >= unix.SizeofRtAttr {
		n := int(binary.NativeEndian.Uint16(b))
		if n < unix.SizeofRtAttr || n > len(b) {
			return nil, errors.New("malformed netlink attribute")
		}
		out[binary.NativeEndian.Uint16(b[2:])&^(unix.NLA_F_NESTED|unix.NLA_F_NET_BYTEORDER)] = b[unix.SizeofRtAttr:n]
		b = b[min((n+3)&^3, len(b)):]
	}
	return out, nil
}

func cString(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// Watch calls changed after every change of interfaces, addresses and routes, until ctx is done or watching fails.
// started is called once the kernel reports changes.
func Watch(ctx context.Context, started, changed func()) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	groups := uint32(unix.RTMGRP_LINK | unix.RTMGRP_IPV4_IFADDR | unix.RTMGRP_IPV6_IFADDR | unix.RTMGRP_IPV4_ROUTE | unix.RTMGRP_IPV6_ROUTE)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: groups}); err != nil {
		return err
	}
	// The timeout is only to notice that ctx is done
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 500_000}); err != nil {
		return err
	}
	started()
	b := make([]byte, 64<<10)
	for ctx.Err() == nil {
		_, from, err := unix.Recvfrom(fd, b, 0)
		switch {
		case errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.ENOBUFS): // some reports were lost
		case err != nil:
			return err
		default:
			if sa, ok := from.(*unix.SockaddrNetlink); !ok || sa.Pid != 0 {
				continue // not from the kernel
			}
		}
		changed()
	}
	return ctx.Err()
}
