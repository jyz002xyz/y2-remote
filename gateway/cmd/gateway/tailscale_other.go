//go:build !windows

package main

// tailscaleProgram returns the tailscale command; it is looked up in PATH.
func tailscaleProgram() (string, error) { return "tailscale", nil }
