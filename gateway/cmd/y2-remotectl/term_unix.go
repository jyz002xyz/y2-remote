//go:build linux || darwin

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTerminal reports whether f is a terminal (character devices such as /dev/null are not): it checks whether the
// terminal attributes can be read (TCGETS on Linux, TIOCGETA on macOS; see ioctlReadTermios).
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}
