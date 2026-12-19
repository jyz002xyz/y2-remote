package main

import "os/exec"

// selftest-cdp is a development tool for Linux; on Windows these only keep the package building (go vet ./...).
// Chrome is stopped as a single process there (no process groups).

func setGroup(*exec.Cmd) {}

func killGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func groupAlive(cmd *exec.Cmd) bool {
	return cmd.Process != nil && cmd.ProcessState == nil
}
