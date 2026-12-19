package ipc

import "golang.org/x/sys/unix"

// peerUID は LOCAL_PEERCRED（getpeereid(3) と同じ情報源）で接続相手の UID を得る（cgo 不使用）。
func peerUID(fd int) (uint32, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	return cred.Uid, nil
}
