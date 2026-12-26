//go:build !linux

package netutil

import "time"

// SleptMargin is how much Slept must grow to mean that the computer slept.
const SleptMargin = 100 * time.Millisecond

// Slept is not implemented here; allowed networks, which it is for, are not either.
func Slept() time.Duration { return 0 }
