//go:build unix

package clipshare

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/jyz002xyz/y2-remote/ipc/safefile"
)

// openReceiveDir opens the folder files from the client are saved in.
func openReceiveDir(dir string) (ReceiveDir, error) {
	d, err := safefile.OpenReceiveDir(dir)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// openRegular opens a regular file of the host clipboard (no symbolic links or special files).
func openRegular(path string) (*os.File, os.FileInfo, error) { return safefile.OpenRegular(path) }

// dupFile duplicates an open file, so that a transfer can read it while the snapshot keeps its own copy.
func dupFile(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}
