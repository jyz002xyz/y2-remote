//go:build linux

// Package netnstest runs a test in network namespaces of its own (tests only). Nothing outside them is changed, and
// no privileges are needed where the system allows unprivileged user namespaces; elsewhere the test is skipped.
package netnstest

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const env = "Y2_TEST_IN_NETNS"

// Run runs f in a new network namespace, by starting the test binary again for this test only.
func Run(t *testing.T, f func(t *testing.T)) {
	t.Helper()
	if os.Getenv(env) == t.Name() {
		f(t)
		return
	}
	if out, err := exec.Command("unshare", "-Urn", "ip", "link", "add", "y2probe", "type", "dummy").CombinedOutput(); err != nil {
		t.Skipf("network namespaces are not available: %v %s", err, out)
	}
	c := exec.Command("unshare", "-Urn", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
	c.Env = append(os.Environ(), env+"="+t.Name())
	out, err := c.CombinedOutput()
	t.Logf("in the namespace:\n%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatal("the test did not run in the namespace")
	}
}

// Command runs a command line (split at spaces) and fails the test if it fails.
func Command(t *testing.T, line string) {
	t.Helper()
	f := strings.Fields(line)
	if out, err := exec.Command(f[0], f[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", line, err, out)
	}
}
