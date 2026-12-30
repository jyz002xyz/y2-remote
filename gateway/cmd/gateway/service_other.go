//go:build !windows

package main

import (
	"fmt"
	"os"
)

// runAsService is the Windows service entry (service_windows.go); elsewhere the gateway is never a service of its own
// (systemd and launchd start it as a plain process).
func runAsService() (bool, int) { return false, 0 }

// checkLocalPath matters only on Windows (see conffile.ServiceWritten).
func checkLocalPath(string) error { return nil }

// runServiceLayout exists only on Windows.
func runServiceLayout([]string) int {
	fmt.Fprintln(os.Stderr, "gateway service-layout is for Windows only")
	return 2
}
