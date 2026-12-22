//go:build !windows

package diag

import (
	"errors"
	"os"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// readFile reads the file (missing: empty), refusing a symbolic link or a file that is not ours.
func readFile(path string) ([]byte, error) {
	b, err := safefile.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

// writeFile replaces the file atomically: the directory is ours and 0700, the file 0600.
func writeFile(_, path string, data []byte) error { return safefile.WriteFileAtomic(path, data) }
