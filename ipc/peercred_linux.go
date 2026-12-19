package ipc

import "golang.org/x/sys/unix"

// peerUID は SO_PEERCRED で接続相手の UID を得る（cgo 不使用）。
func peerUID(fd int) (uint32, error) {
	cred, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, err
	}
	return cred.Uid, nil
}
