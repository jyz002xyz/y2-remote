package lannet

import (
	"errors"
	"net/netip"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

// Kind is what a network looks like to the user.
type Kind int

const (
	KindWired Kind = iota
	KindWifi
	KindVPN
)

// Candidate is a network this machine is connected to now.
type Candidate struct {
	Kind      Kind
	Interface string
	Name      string // of the NetworkManager connection, often the name of the Wi-Fi network; anything may be in it
	Address   netip.Addr
	Line      string        // the value for allow-network
	Problem   vpnnet.Reason // why it cannot be used ("" if it can)
}

// Reasons that only List gives
const (
	ReasonOnlyItself vpnnet.Reason = "range_unknown" // a VPN address without the range of the VPN
	ReasonRange      vpnnet.Reason = "range_not_accepted"
)

func reason(err error) vpnnet.Reason {
	if err == nil {
		return ""
	}
	var r vpnnet.Reason
	if errors.As(err, &r) {
		return r
	}
	return vpnnet.ReasonUnknown
}
