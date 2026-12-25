package netutil

import (
	"time"

	"golang.org/x/sys/unix"
)

// SleptMargin is how much Slept must grow to mean that the computer slept.
const SleptMargin = 100 * time.Millisecond

// Slept returns how long the computer has been asleep since it was started: one of the kernel's clocks goes on during
// sleep and the other does not. Unlike the time of day, neither can be set.
func Slept() time.Duration {
	var boot, mono unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &mono) != nil || unix.ClockGettime(unix.CLOCK_BOOTTIME, &boot) != nil {
		return 0
	}
	return time.Duration(boot.Nano() - mono.Nano())
}
