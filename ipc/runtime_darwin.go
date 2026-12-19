package ipc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// maxSocketPathLen is the longest socket path macOS accepts (sun_path is 104 bytes including the terminating NUL).
const maxSocketPathLen = 103

// getconfPath is the absolute path of getconf (never looked up in PATH).
const getconfPath = "/usr/bin/getconf"

// defaultRuntimeDir is the socket directory when XDG_RUNTIME_DIR is unset: <per-user temporary directory>/y2-remote,
// the same directory the macOS helper uses (confstr(_CS_DARWIN_USER_TEMP_DIR), docs/HELPER-MACOS.md section 2).
//
// Go without cgo cannot call confstr(3), and golang.org/x/sys/unix does not wrap it, so the directory comes from
// `/usr/bin/getconf DARWIN_USER_TEMP_DIR`, which prints the same confstr value. $TMPDIR is not used: it is only an
// environment variable and may be missing or point elsewhere (CI sets it to /tmp).
func defaultRuntimeDir() (string, error) {
	d, err := darwinUserTempDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "y2-remote"), nil
}

var darwinUserTempDir = sync.OnceValues(func() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, getconfPath, "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		return "", fmt.Errorf("cannot get the per-user temporary directory (%s DARWIN_USER_TEMP_DIR): %w", getconfPath, err)
	}
	return checkUserTempDir(strings.TrimSuffix(string(out), "\n"))
})

// checkUserTempDir checks the directory reported by getconf: an absolute path to a directory (not a symbolic link)
// owned by us that others cannot use. It returns the path without a trailing slash.
func checkUserTempDir(d string) (string, error) {
	if d == "" || !filepath.IsAbs(d) || strings.ContainsAny(d, "\x00\n") {
		return "", fmt.Errorf("unexpected per-user temporary directory %q", d)
	}
	d = filepath.Clean(d)
	fi, err := os.Lstat(d)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("per-user temporary directory %s is not a directory (symbolic links are not allowed)", d)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() {
		return "", fmt.Errorf("per-user temporary directory %s is not owned by the current user", d)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("per-user temporary directory %s is accessible by other users (mode %v)", d, fi.Mode().Perm())
	}
	return d, nil
}
