package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/fsutil"
)

// Temporary profiles of headless Chrome (cleanup fixed on 2026-12-19).
//
// A profile is created for each run under a parent directory dedicated to the selftests (profileRoot). The parent
// directory is the environment variable Y2_SELFTEST_PROFILE_ROOT (scripts/selftest-*.sh pass a directory inside the
// script's temporary directory), or $TMPDIR/y2-selftest-chrome when unset.
//
// Before, only the Chrome main process was stopped and the profile removed at once, so files written by child
// processes (the network service and others) before they stopped (Default/Network Persistent State, etc.) recreated
// the directory, and profiles were left in /tmp (61 of them). Now Chrome is stopped with its whole process group, the
// profile is removed after all processes of the group have ended, and removed again if it was recreated. This cleanup
// runs however the run ends (success, failure, timeout, SIGINT, SIGTERM)

// ProfileRootEnv is the environment variable that sets the parent directory of the temporary profiles.
const ProfileRootEnv = "Y2_SELFTEST_PROFILE_ROOT"

func profileRoot() string {
	if r := os.Getenv(ProfileRootEnv); r != "" {
		return r
	}
	return filepath.Join(os.TempDir(), "y2-selftest-chrome")
}

// chromeProc is a started Chrome and its temporary profile.
type chromeProc struct {
	cmd     *exec.Cmd
	profile string
}

// startChrome creates a temporary profile under the dedicated parent directory and starts Chrome in a new process
// group. On failure too, it removes the profile it created before returning.
func startChrome(ctx context.Context, chromePath string, args []string) (*chromeProc, error) {
	root := profileRoot()
	// The default is a fixed name in a shared directory: it must be ours, and not a symbolic link
	if err := fsutil.EnsurePrivateDir(root); err != nil {
		return nil, fmt.Errorf("cannot use the directory for temporary profiles: %w", err)
	}
	profile, err := os.MkdirTemp(root, "profile-")
	if err != nil {
		return nil, err
	}
	all := append([]string{"--user-data-dir=" + profile}, args...)
	cmd := exec.Command(chromePath, append(all, "about:blank")...)
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return nil, fmt.Errorf("cannot start Chrome: %w", err)
	}
	return &chromeProc{cmd: cmd, profile: profile}, nil
}

// stop stops Chrome's whole process group and removes the temporary profile. It may be called more than once.
func (c *chromeProc) stop() {
	if c == nil || c.cmd == nil {
		return
	}
	killGroup(c.cmd)
	_ = c.cmd.Wait()
	// Wait until all child processes (which end separately from the main process) have ended (up to 5 seconds)
	deadline := time.Now().Add(5 * time.Second)
	for groupAlive(c.cmd) && time.Now().Before(deadline) {
		killGroup(c.cmd)
		time.Sleep(50 * time.Millisecond)
	}
	if groupAlive(c.cmd) {
		fmt.Fprintln(os.Stderr, "warning: Chrome processes have not ended after 5 seconds; removing the temporary profile")
	}
	for i := 0; i < 5; i++ {
		_ = os.RemoveAll(c.profile)
		time.Sleep(100 * time.Millisecond)
		if _, err := os.Stat(c.profile); errors.Is(err, os.ErrNotExist) {
			break
		}
	}
	if _, err := os.Stat(c.profile); err == nil {
		fmt.Fprintln(os.Stderr, "warning: could not remove the temporary profile:", c.profile)
	}
	// Remove the parent directory if it became empty (if another run uses it, it is not empty and stays)
	_ = os.Remove(filepath.Dir(c.profile))
	c.cmd = nil
}
