package fsutil

import (
	"errors"
	"os"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// ErrLocked means that another process holds a lock that conflicts with the requested one.
var ErrLocked = errors.New("locked by another process")

// Lock opens path (created with 0600; it must be a regular file owned by us) and locks it without waiting: shared, or
// exclusive. It returns ErrLocked if another process holds a conflicting lock. The lock ends when the returned file is
// closed or the process ends. The file stays.
func Lock(path string, exclusive bool) (*os.File, error) {
	// Creates and checks the file. It is opened again for reading, because Windows does not lock through a handle that
	// can only append (the directory is private, so the file cannot be exchanged in between)
	a, err := safefile.OpenAppend(path)
	if err != nil {
		return nil, err
	}
	a.Close()
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := lockFile(f, exclusive); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
