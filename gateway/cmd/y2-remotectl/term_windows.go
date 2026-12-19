package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// isTerminal reports whether f is a console (GetConsoleMode succeeds only on console handles; a redirected file or
// pipe, such as NUL or a test's input, is not one).
func isTerminal(f *os.File) bool {
	var mode uint32
	return windows.GetConsoleMode(windows.Handle(f.Fd()), &mode) == nil
}
