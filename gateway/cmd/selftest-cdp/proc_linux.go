//go:build linux

package main

import "syscall"

// setDeathSignal makes the Chrome main process stop too when selftest-cdp is killed (SIGKILL and the like).
// Remaining child processes and the profile are cleaned up by the trap of the calling script
func setDeathSignal(a *syscall.SysProcAttr) { a.Pdeathsig = syscall.SIGKILL }
