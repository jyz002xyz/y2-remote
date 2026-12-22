package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
)

func TestNotListening(t *testing.T) {
	wrap := func(err error) error { return fmt.Errorf("%w: %w", admin.ErrUnavailable, err) }
	for err, want := range map[error]bool{
		wrap(os.ErrNotExist):         true,
		wrap(syscall.ECONNREFUSED):   true,
		wrap(os.ErrDeadlineExceeded): false,
		wrap(os.ErrPermission):       false,
		os.ErrNotExist:               false,
	} {
		if got := notListening(err); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
}

// recover goes on only when it is sure that no gateway runs
func TestRecoverNeedsStoppedGateway(t *testing.T) {
	c, out, errOut := newCLI(filepath.Join(t.TempDir(), "none.sock"), "", false)
	c.stateFn = func() (string, error) { return t.TempDir(), nil }
	if code := c.run([]string{"recover"}); code != exitOK || !strings.Contains(out.String(), "no pending change") {
		t.Fatalf("stopped gateway: %d %s%s", code, out, errOut)
	}

	sock, _ := fakeGateway(t, func(admin.Request) admin.Response { return admin.Response{Code: "busy", Error: "busy"} })
	c, _, errOut = newCLI(sock, "", false)
	c.stateFn = func() (string, error) { t.Error("went on"); return "", os.ErrInvalid }
	if code := c.run([]string{"recover"}); code != exitFail || !strings.Contains(errOut.String(), "Cannot tell") {
		t.Fatalf("a gateway that answers with an error: %d %s", code, errOut)
	}
}
