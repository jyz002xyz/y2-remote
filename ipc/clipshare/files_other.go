//go:build !unix

package clipshare

import (
	"errors"
	"os"
)

// errNoFiles: file transfers are not implemented on this operating system yet (offers are rejected with "disabled",
// files on the host clipboard are not announced).
var errNoFiles = errors.New("file transfers are not supported on this operating system")

func openReceiveDir(string) (ReceiveDir, error)         { return nil, errNoFiles }
func openRegular(string) (*os.File, os.FileInfo, error) { return nil, nil, errNoFiles }
func dupFile(*os.File) (*os.File, error)                { return nil, errNoFiles }
