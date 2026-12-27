package video

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// CanSound reports whether the y2-capture at path can record the host's sound.
func CanSound(path string) bool {
	if path == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, path, "--check-sound").Run() == nil
}

// soundEnv returns env without the variables of PipeWire's clients that choose what a stream is connected to
// (PIPEWIRE_NODE, PIPEWIRE_PROPS and the like): set for other programs, they could turn the recording of the output into
// one of a microphone. Those that say where PipeWire is stay.
func soundEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.HasPrefix(k, "PIPEWIRE_") && k != "PIPEWIRE_REMOTE" && k != "PIPEWIRE_RUNTIME_DIR"
	})
}

// RunSound records what the host plays with the y2-capture at path until ctx ends, and passes each Opus packet to out.
// It returns nil if ctx ended, otherwise why the recording ended. The recording is over when it returns.
func RunSound(ctx context.Context, path string, out func(pts uint64, packet []byte) error) error {
	cmd := exec.CommandContext(ctx, path, "--sound")
	cmd.Env = soundEnv(os.Environ())
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdin, err := cmd.StdinPipe() // held open: y2-capture ends when it closes, also if this process is killed
	if err != nil {
		return err
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	hdr := make([]byte, framedHeader)
	var rerr error
	for {
		var p []byte
		var pts uint64
		if p, pts, rerr = readFramed(stdout, hdr); rerr != nil {
			break
		}
		if len(p) > ipc.MaxAudioData {
			rerr = fmt.Errorf("%w (packet of %d bytes)", ErrFramed, len(p))
			break
		}
		if rerr = out(pts, p); rerr != nil {
			break
		}
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return nil
	}
	if s := bytes.TrimSpace(stderr.Bytes()); len(s) > 0 {
		return errors.New(string(s))
	}
	return rerr
}
