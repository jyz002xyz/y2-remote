//go:build windows

package main

import (
	"path/filepath"

	"github.com/jyz002xyz/y2-remote/ipc/conffile"
	"golang.org/x/sys/windows"
)

// tailscaleProgram returns the tailscale command where Tailscale's installer puts it. PATH is not used: a directory in it
// that others can write to would let them run a program as the gateway's service account.
func tailscaleProgram() (string, error) {
	dir, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "Tailscale", "tailscale.exe")
	return p, conffile.CheckProgram(p)
}
