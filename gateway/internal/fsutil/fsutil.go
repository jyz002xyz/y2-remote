// Package fsutil は秘密を含むファイルの置き場所（0700 のディレクトリ、0600 のファイル、原子的な書き換え）を扱う。
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// EnsurePrivateDir は dir を 0700 で用意し（途中のディレクトリも 0700 で作る）、
// 自分の所有でシンボリックリンクでないことを確認する。パーミッションが緩ければ 0700 に直す。
func EnsurePrivateDir(dir string) error {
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
	if err := checkOwner(dir, fi); err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// CheckPrivateFile は path が自分の所有する通常ファイル（シンボリックリンク不可）であることを確認し、
// パーミッションが 0600 より緩ければ 0600 に直す。ファイルがなければ os.ErrNotExist を返す。
func CheckPrivateFile(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s は通常ファイルではありません（シンボリックリンクは不可）", path)
	}
	if err := checkOwner(path, fi); err != nil {
		return err
	}
	if fi.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func checkOwner(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s の所有者を確認できません", path)
	}
	if int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s の所有者が自分ではありません (uid %d)", path, st.Uid)
	}
	return nil
}

// WriteFileAtomic は data を path に原子的に書く。同じディレクトリの一時ファイル（0600）に書いて fsync し、
// rename で置き換えてからディレクトリも fsync する。途中で失敗しても元のファイルは壊れない。
func WriteFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err = f.Chmod(0o600); err != nil {
		return err
	}
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	d, derr := os.Open(dir)
	if derr == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

// ConfigDir は $XDG_CONFIG_HOME/y2-remote（未設定なら ~/.config/y2-remote）を返す。
func ConfigDir() (string, error) { return xdgDir("XDG_CONFIG_HOME", ".config") }

// StateDir は $XDG_STATE_HOME/y2-remote（未設定なら ~/.local/state/y2-remote）を返す。
func StateDir() (string, error) { return xdgDir("XDG_STATE_HOME", filepath.Join(".local", "state")) }

func xdgDir(env, fallback string) (string, error) {
	if d := os.Getenv(env); d != "" {
		if !filepath.IsAbs(d) {
			return "", fmt.Errorf("%s は絶対パスで指定してください: %q", env, d)
		}
		return filepath.Join(d, "y2-remote"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, fallback, "y2-remote"), nil
}
