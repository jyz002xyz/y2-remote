package vpnnet

import (
	"context"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/rtnl"
)

// Watch reports changes of interfaces, addresses and routes: ok is false while they cannot be seen, in which case the
// network must not be used. It returns when ctx is done.
func (n Network) Watch(ctx context.Context, changed func(ok bool)) {
	for ctx.Err() == nil {
		_ = rtnl.Watch(ctx, func() { changed(true) }, func() { changed(true) })
		changed(false)
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
