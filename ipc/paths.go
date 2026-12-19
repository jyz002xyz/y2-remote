package ipc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// Default per-user directories of y2-remote when the XDG_* variables are not set. The XDG_* variables are honoured on
// every operating system (the tests rely on them; see TestSandbox), so these are only the fallbacks:
//
//	          configuration                              state (audit log, pending settings)
//	Linux     ~/.config/y2-remote                        ~/.local/state/y2-remote
//	macOS     ~/Library/Application Support/y2-remote    ~/Library/Application Support/y2-remote/state
//	Windows   %APPDATA%\y2-remote                        %LOCALAPPDATA%\y2-remote
//
// On macOS the logs go to ~/Library/Logs/y2-remote through the LaunchAgent (standard error), not through these.

// DefaultConfigDir returns the default per-user configuration directory of y2-remote (see above).
func DefaultConfigDir() (string, error) { return defaultUserDir(runtime.GOOS, false, os.Getenv) }

// DefaultStateDir returns the default per-user state directory of y2-remote (see above).
func DefaultStateDir() (string, error) { return defaultUserDir(runtime.GOOS, true, os.Getenv) }

// defaultUserDir is DefaultConfigDir/DefaultStateDir for goos, reading the environment through getenv (for tests).
func defaultUserDir(goos string, state bool, getenv func(string) string) (string, error) {
	if goos == "windows" {
		env := "APPDATA"
		if state {
			env = "LOCALAPPDATA"
		}
		d := getenv(env)
		if d == "" || !filepath.IsAbs(d) {
			return "", fmt.Errorf("%%%s%% is not set to an absolute path", env)
		}
		return filepath.Join(d, "y2-remote"), nil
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
