//go:build windows

package ipc

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The restrictions hold for the rest of the process, so the test runs in a process of its own
func TestHardenProcess(t *testing.T) {
	const env = "Y2_TEST_HARDEN"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(env) != "" {
		if err := HardenProcess(); err != nil {
			t.Fatal(err)
		}
		if _, err := windows.VirtualAlloc(0, 4096, windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_EXECUTE_READWRITE); err == nil {
			t.Error("executable memory was allocated")
		}
		// this program is not signed by Microsoft: it can still be started
		if err := exec.Command(exe, "-test.run=^$").Run(); err != nil {
			t.Errorf("starting a program: %v", err)
		}
		return
	}
	cmd := exec.Command(exe, "-test.run=^TestHardenProcess$", "-test.v")
	cmd.Env = append(os.Environ(), env+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "PASS") {
		t.Errorf("%v\n%s", err, out)
	}
}
