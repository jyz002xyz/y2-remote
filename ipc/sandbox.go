package ipc

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// SandboxEnv is set to "1" by TestSandbox. Default (resident) y2-remote paths may be used by a Go test binary only
// when it is set, i.e. only after XDG_RUNTIME_DIR, XDG_CONFIG_HOME and XDG_STATE_HOME point at temporary directories.
const SandboxEnv = "Y2_TEST_SANDBOX"

// GuardDefaultPath panics when a Go test binary is about to use a default y2-remote path (socket, configuration or
// state) without a sandbox. It does nothing outside tests. what names the path for the message.
// This is the test-side guard against tests touching the resident gateway and helper.
func GuardDefaultPath(what string) {
	if !testing.Testing() || os.Getenv(SandboxEnv) == "1" {
		return
	}
	panic(fmt.Sprintf("y2-remote test sandbox: a test is using the default %s without a sandbox; "+
		"call ipc.TestSandbox in TestMain (it sets temporary XDG_* directories and %s=1)", what, SandboxEnv))
}

// TestSandbox points XDG_RUNTIME_DIR, XDG_CONFIG_HOME and XDG_STATE_HOME at new temporary directories (0700),
// sets HOME to a temporary directory as well (so the ~/.y2-remote and ~/.config fallbacks are sandboxed too; on
// Windows also USERPROFILE, APPDATA, LOCALAPPDATA and ProgramData, the base of the gateway's service layout),
// sets SandboxEnv=1, and returns a function that removes the directories. Use it from TestMain:
//
//	func TestMain(m *testing.M) {
//		done := ipc.TestSandbox()
//		code := m.Run()
//		done()
//		os.Exit(code)
//	}
func TestSandbox() (cleanup func()) {
	dir, err := os.MkdirTemp("", "y2-remote-test-")
	if err != nil {
		panic(err)
	}
	vars := []string{"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "HOME"}
	if runtime.GOOS == "windows" {
		// the Windows fallbacks (DefaultConfigDir, DefaultStateDir, os.UserHomeDir) read these instead of HOME
		vars = append(vars, "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramData")
	}
	for _, k := range vars {
		d := filepath.Join(dir, k)
		if err := os.Mkdir(d, 0o700); err != nil {
			panic(err)
		}
		os.Setenv(k, d)
	}
	os.Setenv(SandboxEnv, "1")
	return func() { os.RemoveAll(dir) }
}
