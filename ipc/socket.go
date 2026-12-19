//go:build linux || darwin

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultSocketPath は既定のソケットパスを返す。
// $XDG_RUNTIME_DIR/y2-remote/helper.sock、未設定なら ~/.y2-remote/helper.sock。
func DefaultSocketPath() (string, error) { return runtimePath("helper.sock") }

// DefaultAdminSocketPath はゲートウェイの管理用ソケットの既定パスを返す。
// $XDG_RUNTIME_DIR/y2-remote/admin.sock、未設定なら ~/.y2-remote/admin.sock。
func DefaultAdminSocketPath() (string, error) { return runtimePath("admin.sock") }

func runtimePath(name string) (string, error) {
	if d := os.Getenv("XDG_RUNTIME_DIR"); d != "" {
		return filepath.Join(d, "y2-remote", name), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("ソケットの置き場所を決められません: %w", err)
	}
	return filepath.Join(home, ".y2-remote", name), nil
}

// ensureDir はソケット用ディレクトリを 0700 で用意し、自分の所有でシンボリックリンクでないことを確認する。
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s はディレクトリではありません（シンボリックリンクは不可）", dir)
	}
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		return err
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s の所有者が自分ではありません (uid %d)", dir, st.Uid)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// Listen はソケットを作って待ち受ける（ヘルパーの IPC とゲートウェイの管理用ソケットで共用）。
// ディレクトリ 0700、ソケット 0600。
// 既存のソケットが応答する（別のプロセスが動いている）場合はエラー。応答しない古いソケットは削除する。
func Listen(path string) (*net.UnixListener, error) {
	if err := ensureDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s はソケットではありません。削除しません", path)
		}
		if c, err := net.DialTimeout("unix", path, 500*time.Millisecond); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s で別のプロセスが待ち受け中です", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	old := unix.Umask(0o177) // 作成直後から 0600 になるように
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	unix.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Dial はソケットに接続し、相手（待ち受け側）の UID が自分と同じかを確認する。
func Dial(path string) (*net.UnixConn, error) {
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := CheckPeerUID(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// AcceptChecked は接続を受け付け、相手の UID が自分と同じかを確認する。不一致なら閉じてエラーを返す。
func AcceptChecked(l *net.UnixListener) (*net.UnixConn, error) {
	c, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	if err := CheckPeerUID(c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// CheckPeerUID は接続相手のプロセスの UID が自分と同じかを確認する。
func CheckPeerUID(c *net.UnixConn) error {
	rc, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var uid uint32
	var cerr error
	if err := rc.Control(func(fd uintptr) { uid, cerr = peerUID(int(fd)) }); err != nil {
		return err
	}
	if cerr != nil {
		return fmt.Errorf("ピア資格情報を取得できません: %w", cerr)
	}
	if int(uid) != os.Getuid() {
		return fmt.Errorf("%w (相手 %d, 自分 %d)", ErrPeerUID, uid, os.Getuid())
	}
	return nil
}
