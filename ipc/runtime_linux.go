package ipc

import (
	"os"
	"path/filepath"
)

// maxSocketPathLen is the longest socket path Linux accepts (sun_path is 108 bytes; the NUL is optional).
const maxSocketPathLen = 108

// defaultRuntimeDir is the socket directory when XDG_RUNTIME_DIR is unset: ~/.y2-remote.
func defaultRuntimeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".y2-remote"), nil
}
