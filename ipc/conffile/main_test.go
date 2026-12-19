package conffile

import (
	"os"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// TestMain runs the tests with temporary XDG directories, so that the default paths (Paths) never point at the
// resident gateway's configuration.
func TestMain(m *testing.M) {
	done := ipc.TestSandbox()
	code := m.Run()
	done()
	os.Exit(code)
}
