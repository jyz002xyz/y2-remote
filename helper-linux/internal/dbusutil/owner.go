// Package dbusutil has small helpers for D-Bus clients.
package dbusutil

import (
	"context"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// Owner tells whether a signal came from the owner of a well-known name. Matching rules are not enough for this: any
// program on the bus can address a signal with any path, interface and member directly to our connection.
type Owner struct {
	lookup func() (string, error)
	now    func() time.Time

	mu      sync.Mutex
	current string
	next    time.Time // no lookup before this
}

const lookupInterval = time.Second

// NewOwner looks up the owner of name on c.
func NewOwner(c *dbus.Conn, name string) *Owner {
	return newOwner(func() (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var id string
		err := c.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.GetNameOwner", 0, name).Store(&id)
		return id, err
	}, time.Now)
}

func newOwner(lookup func() (string, error), now func() time.Time) *Owner {
	o := &Owner{lookup: lookup, now: now}
	o.current, _ = lookup()
	return o
}

// Sent reports whether sender (the unique name in a signal) is the owner. For another sender the owner is looked up
// again, at most once per second, because the service may have been started again.
func (o *Owner) Sent(sender string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if sender == "" {
		return false
	}
	if sender == o.current {
		return true
	}
	if now := o.now(); !now.Before(o.next) {
		o.next = now.Add(lookupInterval)
		if id, err := o.lookup(); err == nil {
			o.current = id
		}
	}
	return sender == o.current
}
