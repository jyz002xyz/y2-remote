package vpnnet

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// findLink asks the kernel for the interface called name (nil if there is none).
func findLink(name string) (*link, error) {
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		m := &msgs[i]
		if m.Header.Type != syscall.RTM_NEWLINK {
			continue
		}
		if len(m.Data) < syscall.SizeofIfInfomsg {
			return nil, errors.New("short RTM_NEWLINK message")
		}
		ifi := (*syscall.IfInfomsg)(unsafe.Pointer(&m.Data[0]))
		attrs, err := parseAttrs(m.Data[syscall.SizeofIfInfomsg:])
		if err != nil {
			return nil, err
		}
		if cString(attrs[unix.IFLA_IFNAME]) != name {
			continue
		}
		info, err := parseAttrs(attrs[unix.IFLA_LINKINFO])
		if err != nil {
			return nil, err
		}
		kind := cString(info[unix.IFLA_INFO_KIND])
		l := &link{
			index: int(ifi.Index),
			// A TUN interface can outlive the VPN program; IFF_LOWER_UP says that a program is using it
			up: ifi.Flags&syscall.IFF_UP != 0 && (kind != "tun" || ifi.Flags&unix.IFF_LOWER_UP != 0),
			// "tun" is also the kind of TAP interfaces, which carry Ethernet and are often bridged to a LAN
			tunnel: (kind == "wireguard" || kind == "tun") && ifi.Type == unix.ARPHRD_NONE,
		}
		if l.addrs, err = addrs(l.index); err != nil {
			return nil, err
		}
		return l, nil
	}
	return nil, nil
}

func addrs(index int) ([]netip.Addr, error) {
	i, err := net.InterfaceByIndex(index)
	if err != nil {
		return nil, err
	}
	as, err := i.Addrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				out = append(out, ip)
			}
		}
	}
	return out, nil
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
