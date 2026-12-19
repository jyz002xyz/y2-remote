package ipc

import "golang.org/x/sys/unix"

// peerUID gets the peer's UID via LOCAL_PEERCRED (the same source as getpeereid(3)), without cgo.
func peerUID(fd int) (uint32, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	return cred.Uid, nil
}
