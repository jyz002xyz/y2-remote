package video

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// soundCapture writes a stand-in for y2-capture that sends the records and then waits to be stopped.
func soundCapture(t *testing.T, records ...[]byte) (path, env string) {
	t.Helper()
	d := t.TempDir()
	path, env = filepath.Join(d, "y2-capture"), filepath.Join(d, "env")
	var all []byte
	for _, r := range records {
		all = append(all, framedRecord(r, 20000)...)
	}
	if err := os.WriteFile(filepath.Join(d, "out"), all, 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nenv > '" + env + "'\ncat '" + d + "/out'\nexec cat > /dev/null\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, env
}

// Settings meant for other programs do not choose what is recorded
func TestSoundEnv(t *testing.T) {
	t.Setenv("PIPEWIRE_NODE", "42")
	t.Setenv("PIPEWIRE_PROPS", "{ stream.capture.sink = false }")
	t.Setenv("PIPEWIRE_REMOTE", "pipewire-0")
	path, env := soundCapture(t, []byte{0xfc})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	n := 0
	err := RunSound(ctx, path, func(pts uint64, p []byte) error {
		n++
		if pts != 20000 || len(p) != 1 {
			t.Errorf("%d %v", pts, p)
		}
		cancel()
		return nil
	})
	if err != nil || n != 1 {
		t.Fatalf("%d packets, %v", n, err)
	}
	b, err := os.ReadFile(env)
	if err != nil {
		t.Fatal(err)
	}
	got := "\n" + string(b)
	if strings.Contains(got, "\nPIPEWIRE_NODE=") || strings.Contains(got, "\nPIPEWIRE_PROPS=") {
		t.Error("passed on to y2-capture")
	}
	if !strings.Contains(got, "\nPIPEWIRE_REMOTE=pipewire-0\n") || !strings.Contains(got, "\nPATH=") {
		t.Error("too much was removed")
	}
}

// A packet too large for the gateway ends the recording instead of the connection
func TestSoundPacketTooLarge(t *testing.T) {
	path, _ := soundCapture(t, make([]byte, ipc.MaxAudioData), make([]byte, ipc.MaxAudioData+1))
	n := 0
	err := RunSound(t.Context(), path, func(uint64, []byte) error { n++; return nil })
	if !errors.Is(err, ErrFramed) || n != 1 {
		t.Fatalf("%d packets, %v", n, err)
	}
}
