//go:build !windows

// y2-remote-launcher runs only as a Windows service. This stub keeps the module building on other systems.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "y2-remote-launcher runs only on Windows")
	os.Exit(2)
}
