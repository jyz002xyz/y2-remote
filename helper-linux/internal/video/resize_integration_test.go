package video

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
)

// probe returns the size of an H.264 access unit as ffprobe sees it.
func probe(t *testing.T, au []byte) string {
	t.Helper()
	cmd := exec.Command("ffprobe", "-v", "error", "-f", "h264", "-show_entries", "stream=width,height", "-of", "csv=p=0:s=x", "-")
	cmd.Stdin = bytes.NewReader(au)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// TestResizeWithMutter runs against a real GNOME session (opt-in: Y2_RESIZE_INTEGRATION=<path of y2-capture>, in a
// session without a physical monitor that may be disturbed). The virtual monitor takes the size of each Resize, the
// frames have it, and the same Mutter session goes on.
func TestResizeWithMutter(t *testing.T) {
	capture := os.Getenv("Y2_RESIZE_INTEGRATION")
	if capture == "" {
		t.Skip("set Y2_RESIZE_INTEGRATION to run against a real GNOME session")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	o := &mutter.Opener{Capture: mutter.CaptureVirtual, VirtualWidth: 1280, VirtualHeight: 720, VirtualRefresh: 30,
		CursorMode: mutter.CursorMetadata, Log: log}
	if !o.CanFit(ctx) {
		t.Fatal("not a session without a physical monitor")
	}
	o.Fit(1280, 720)
	s, err := o.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e := &Encoder{Capture: capture, Choice: os.Getenv("Y2_RESIZE_ENCODER"), Params: Params{FPS: 30, BitrateKbps: 4000}, Log: log}
	type sized struct {
		Frame
		w, h int
	}
	frames, done := make(chan sized, 10000), make(chan error, 1)
	rctx, stop := context.WithCancel(ctx)
	go func() {
		var now Info
		done <- e.Run(rctx, s.Stream(), func(i Info) {
			s.(backend.Resizer).SetSize(i.ScreenWidth, i.ScreenHeight)
			now = i
		}, func(f Frame) error { frames <- sized{f, now.ScreenWidth, now.ScreenHeight}; return nil })
	}()
	monitors := func() string {
		out, err := exec.Command("gdbus", "call", "--session", "--dest", "org.gnome.Mutter.DisplayConfig", "--object-path",
			"/org/gnome/Mutter/DisplayConfig", "--method", "org.gnome.Mutter.DisplayConfig.GetCurrentState").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	hook := os.Getenv("Y2_RESIZE_HOOK") // a command run after each size, with the size as its argument (screenshots, windows)
	for _, z := range [][2]int{{1280, 720}, {640, 984}, {960, 446}, {2560, 1440}, {320, 240}, {640, 984}, {1280, 720}} {
		at := time.Now()
		e.Resize(z[0], z[1])
		var first *sized
		for first == nil {
			select {
			case f := <-frames:
				if f.w == z[0] && f.h == z[1] {
					first = &f
				}
			case err := <-done:
				t.Fatalf("%dx%d: the encoder ended: %v", z[0], z[1], err)
			}
		}
		t.Logf("%dx%d: first frame after %v", z[0], z[1], time.Since(at).Round(time.Millisecond))
		if got := probe(t, first.Data); got != fmt.Sprintf("%dx%d", z[0], z[1]) {
			t.Errorf("the first frame at %dx%d is %s", z[0], z[1], got)
		}
		if m := monitors(); !strings.Contains(m, fmt.Sprintf("%d, %d, ", z[0], z[1])) {
			t.Errorf("%dx%d is not the monitor's size: %s", z[0], z[1], m)
		}
		if st := s.Stream(); st.PointerWidth != float64(z[0]) || st.PointerHeight != float64(z[1]) {
			t.Errorf("pointer range %vx%v", st.PointerWidth, st.PointerHeight)
		}
		if hook != "" {
			out, err := exec.Command(hook, fmt.Sprintf("%dx%d", z[0], z[1])).CombinedOutput()
			t.Logf("%s %v", out, err)
		}
		select {
		case <-s.Done():
			t.Fatal("the session ended")
		default:
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
