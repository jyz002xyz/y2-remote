package ipc

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Default per-user directories of y2-remote when the XDG_* variables are not set. The XDG_* variables are honoured on
// every operating system (the tests rely on them; see TestSandbox), so these are only the fallbacks:
//
//	          configuration                              state (audit log, pending settings)
//	Linux     ~/.config/y2-remote                        ~/.local/state/y2-remote
//	macOS     ~/Library/Application Support/y2-remote    ~/Library/Application Support/y2-remote/state
//	Windows   %ProgramData%\y2-remote\gateway            %ProgramData%\y2-remote\gateway\state
//
// On macOS the logs go to ~/Library/Logs/y2-remote through the LaunchAgent (standard error), not through these.
// On Windows the gateway runs as a service (NT SERVICE\y2-remote-gateway), so its directories are the service layout
// rather than a user profile; %ProgramData%\y2-remote and ...\gateway must belong to SYSTEM or Administrators with a
// protected DACL (ipc/safefile EnsureServiceDir checks them and never repairs them).

// DefaultConfigDir returns the default per-user configuration directory of y2-remote (see above).
func DefaultConfigDir() (string, error) { return defaultUserDir(runtime.GOOS, false, os.Getenv) }

// DefaultStateDir returns the default per-user state directory of y2-remote (see above).
func DefaultStateDir() (string, error) { return defaultUserDir(runtime.GOOS, true, os.Getenv) }

// isWindowsAbs reports whether p is an absolute Windows drive path (C:\...), on any operating system.
func isWindowsAbs(p string) bool {
	return len(p) >= 3 && p[1] == ':' && p[2] == '\\' &&
		((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z'))
}

// defaultUserDir is DefaultConfigDir/DefaultStateDir for goos, reading the environment through getenv (for tests).
func defaultUserDir(goos string, state bool, getenv func(string) string) (string, error) {
	if goos == "windows" {
		// The same rule as safefile.ProgramData (which is used on Windows itself): C:\ProgramData if the variable is
		// missing or relative. Joined with "\" so that the result is a Windows path even when tested on another OS
		d := getenv("ProgramData")
		if d == "" || !isWindowsAbs(d) {
			d = `C:\ProgramData`
		}
		d = strings.TrimRight(d, `\`) + `\y2-remote\gateway`
		if state {
			d += `\state`
		}
		return d, nil
	}
	home := getenv("HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = h
	}
	if !filepath.IsAbs(home) {
		return "", errors.New("the home directory is not an absolute path")
	}
	switch {
	case goos == "darwin" && state:
		return filepath.Join(home, "Library", "Application Support", "y2-remote", "state"), nil
	case goos == "darwin":
		return filepath.Join(home, "Library", "Application Support", "y2-remote"), nil
	case state:
		return filepath.Join(home, ".local", "state", "y2-remote"), nil
	default:
		return filepath.Join(home, ".config", "y2-remote"), nil
	}
}
