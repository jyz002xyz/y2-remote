package shell

import (
	"errors"
	"path/filepath"
	"runtime"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// SocketPath returns the socket of the service: the one that was set, or shell.sock next to the admin socket.
func SocketPath(set string) (string, error) {
	if err := Supported(); err != nil {
		return "", err
	}
	if set != "" {
		return set, nil
	}
	p, err := ipc.DefaultAdminSocketPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "shell.sock"), nil
}

// Supported returns an error where terminals cannot be opened.
func Supported() error {
	if runtime.GOOS != "linux" {
		return errors.New("terminals (shell = true) are supported only on Linux")
	}
	return nil
}
