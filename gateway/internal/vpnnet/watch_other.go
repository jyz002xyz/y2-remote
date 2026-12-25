//go:build !linux

package vpnnet

import "context"

// Watch does nothing here: the network is never open.
func (n Network) Watch(ctx context.Context, _ func(ok bool)) { <-ctx.Done() }
