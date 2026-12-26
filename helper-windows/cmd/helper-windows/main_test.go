//go:build windows

package main

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// The helper that runs as SYSTEM takes neither another client account nor another program to start.
func TestSecureRoleRefusesTestOptions(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	params := video.Params{FPS: 30, BitrateKbps: 4000, Output: "primary", FollowInputDesktop: true}
	for _, c := range []struct{ sid, wincap string }{
		{"S-1-1-0", ""},
		{"", `C:\does\not\exist\y2-wincap.exe`},
	} {
		err := run(log, ipc.PipeRoleSecure, c.sid, c.wincap, params)
		if err == nil || !strings.Contains(err.Error(), "-role secure") {
			t.Errorf("sid %q, wincap %q: %v", c.sid, c.wincap, err)
		}
	}
}
