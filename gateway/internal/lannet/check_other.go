//go:build !linux

package lannet

import (
	"context"

	"github.com/jyz002xyz/y2-remote/gateway/internal/vpnnet"
)

type nmClient struct{}

// List is not implemented here.
func List() ([]Candidate, bool, error) { return nil, false, vpnnet.ErrUnsupported }

func (n *Network) check() (vpnnet.State, error) { return vpnnet.State{}, vpnnet.ErrUnsupported }

// Watch does nothing here: the network is never open.
func (n *Network) Watch(ctx context.Context, _ func(ok bool)) { <-ctx.Done() }
