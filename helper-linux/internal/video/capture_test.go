package video

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/cursor"
)

// y2-capture arguments: the leading options (--framed, maximum keyframe interval) and, after "--", the rest of the
// gst-launch-1.0 pipeline without videorate and framerate, with fdsink replaced by appsink name=y2out (plan R)
func TestCaptureArgs(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, c := range []struct {
		elem, conv string
		remote     *os.File
	}{
		{"vah264lpenc", ConvGPU, nil}, {"vah264lpenc", ConvCPU, nil}, {"x264enc", "", nil}, {"x264enc", "", f},
	} {
		st := backend.Stream{Node: 63, Width: 1280, Height: 720, Remote: c.remote, CursorMetadata: true}
		p := Params{FPS: 30, BitrateKbps: 4000}
		a := CaptureArgs(c.elem, c.conv, st, p)
		head := "--node 63 --cursor-fd 3 --fps 30 --keepalive-ms 100 --framed --idr-ms 1000"
		if c.remote != nil {
			head += " --pw-fd 4"
		}
		i := slices.Index(a, "--")
		if i < 0 || strings.Join(a[:i], " ") != head {
			t.Fatalf("%s: head %q", c.elem, a)
		}
		gst := Pipeline(c.elem, c.conv, st, p)
		j := slices.Index(gst, "sync=true") // after pipewiresrc ... ! identity sync=true !
		if j < 0 {
			t.Fatalf("%q", gst)
		}
		// The gst-launch path without videorate, framerate and fdsink
		var want []string
		g := gst[j+2:]
		for k := 0; k < len(g); k++ {
			switch {
			case g[k] == "videorate":
				k++ // the following "!"
			case strings.HasPrefix(g[k], "video/x-raw(memory:VAMemory),framerate="):
				k++
			case strings.Contains(g[k], ",framerate="):
				want = append(want, g[k][:strings.Index(g[k], ",framerate=")])
			case g[k] == "vah264lpenc" || g[k] == "x264enc":
				want = append(want, "appsink", "name=y2mid", "appsrc", "name=y2enc", "!", g[k])
			case g[k] == "fdsink":
				want = append(want, "appsink", "name=y2out")
				k = len(g)
			default:
				want = append(want, g[k])
			}
		}
		if !slices.Equal(a[i+1:], want) {
			t.Errorf("%s/%s: rest of the pipeline:\n%q\n%q", c.elem, c.conv, a[i+1:], want)
		}
		rest := strings.Join(a[i+1:], " ")
		if strings.Contains(rest, "videorate") || strings.Contains(rest, "framerate") || strings.Contains(rest, "pipewiresrc") ||
			strings.Contains(rest, "identity") || !strings.HasSuffix(rest, "alignment=au ! appsink name=y2out") {
			t.Errorf("%s: %s", c.elem, rest)
		}
		if !strings.Contains(strings.Join(gst, " "), "videorate") {
			t.Errorf("%s: the pipewiresrc path must keep videorate", c.elem)
		}
	}
}

// framedAUs writes n --framed AUs (AUD + IDR slice) to a file and returns its path (the fake y2-capture cats it)
func framedAUs(t *testing.T, n int) string {
	t.Helper()
	au := []byte{0, 0, 0, 1, 9, 0xf0, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0}
	var b []byte
	for i := range n {
		b = append(b, framedRecord(au, uint64(i)*33333)...)
	}
	p := filepath.Join(t.TempDir(), "aus")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeCapture creates a fake y2-capture (a shell script)
func fakeCapture(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "y2-capture")
	if err := os.WriteFile(p, []byte("#!/bin/bash\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func testEncoder(capture string) *Encoder {
	return testEncoderChoice(capture, X264)
}

func testEncoderChoice(capture, choice string) *Encoder {
	return &Encoder{Gst: "/bin/false", Capture: capture, Choice: choice, Params: Params{FPS: 30},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Has: func(string) bool { return true }}
}

// Resize starts y2-capture again with --size, at once and without counting as a crash. A stream whose size is fixed is
// recorded as before, without --size
func TestRunCaptureResize(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	e := testEncoder(fakeCapture(t, "echo \"$*\" >> "+logf+"\ncat "+framedAUs(t, 2)+"\nread -r -t 20 line\nexit 0\n"))
	run := func(st backend.Stream, sizes ...[2]int) (infos []string) {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		frames := 0
		if err := e.Run(ctx, st, func(i Info) {
			infos = append(infos, fmt.Sprintf("%dx%d", i.ScreenWidth, i.ScreenHeight))
			frames = 0
		}, func(Frame) error {
			if frames++; frames != 2 {
				return nil
			}
			if len(sizes) == 0 {
				cancel()
				return nil
			}
			e.Resize(sizes[0][0], sizes[0][1])
			sizes = sizes[1:]
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return infos
	}
	start := time.Now()
	st := backend.Stream{Node: 1, Width: 640, Height: 984, CursorMetadata: true, Resizable: true}
	got := run(st, [2]int{960, 446}, [2]int{640, 984}, [2]int{320, 320}, [2]int{1280, 720}, [2]int{640, 480})
	if strings.Join(got, " ") != "640x984 960x446 640x984 320x320 1280x720 640x480" {
		t.Fatalf("%q", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v (a restart after a crash waits)", d)
	}
	b, err := os.ReadFile(logf)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if !strings.Contains(l, "--size "+got[i]+" ") {
			t.Fatalf("run %d: %s", i, l)
		}
	}
	if err := os.Remove(logf); err != nil {
		t.Fatal(err)
	}
	st.Resizable, st.Width, st.Height = false, 1280, 720
	if got := run(st); strings.Join(got, " ") != "1280x720" {
		t.Fatalf("%q", got)
	}
	if b, _ = os.ReadFile(logf); len(b) == 0 || strings.Contains(string(b), "--size") {
		t.Fatalf("%s", b)
	}
}

// A Resize right before sharing ends says nothing about the next sharing: a y2-capture that does not work there is given
// up as always, instead of being started again and again
func TestRunCaptureResizeAtTheEnd(t *testing.T) {
	for _, resizable := range []bool{false, true} {
		logf := filepath.Join(t.TempDir(), "log")
		e := testEncoder(fakeCapture(t, "echo start >> "+logf+"\nexit 1\n"))
		e.Resize(640, 480)
		st := backend.Stream{Node: 1, Width: 1280, Height: 720, CursorMetadata: true, Resizable: resizable}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := e.Run(ctx, st, func(Info) {
			if !resizable {
				e.Resize(320, 480) // (this one must not start it again)
			}
		}, func(Frame) error { return nil })
		cancel()
		if !errors.Is(err, ErrCaptureBroken) {
			t.Errorf("resizable=%v: %v", resizable, err)
		}
		if b, _ := os.ReadFile(logf); strings.Count(string(b), "start") != 1 {
			t.Errorf("resizable=%v: started %d times", resizable, strings.Count(string(b), "start"))
		}
	}
}

// If it ends before producing the first frame, it is not usable (ErrCaptureBroken)
func TestRunCaptureBrokenAtStart(t *testing.T) {
	e := testEncoder(fakeCapture(t, "echo cannot start >&2; exit 1\n"))
	st := backend.Stream{Node: 1, Width: 640, Height: 480, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := e.Run(ctx, st, func(Info) {}, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) {
		t.Fatalf("%v", err)
	}
	// The same when there is no path
	if err := testEncoder("").Run(ctx, st, func(Info) {}, func(Frame) error { return nil }); !errors.Is(err, ErrCaptureBroken) {
		t.Fatalf("no path: %v", err)
	}
}

// If it keeps crashing after producing frames, it is not usable on the third time. Cursor messages and the resend
// command also get through
func TestRunCaptureCrashes(t *testing.T) {
	// Output 3 AUs (AUD + IDR slice); on a resend command write FORMAT (1280x720) to fd 3; then exit abnormally
	script := `cat ` + framedAUs(t, 3) + `
printf '\x01\x00\x00\x00\x08\x00\x00\x00\x00\x05\x00\x00\xd0\x02\x00\x00' >&3
if read -r -t 3 line && [ "$line" = resend ]; then
  printf '\x01\x00\x00\x00\x08\x00\x00\x00\x00\x05\x00\x00\xd0\x02\x00\x00' >&3
fi
sleep 0.3 # what is still unread when y2-capture exits is dropped
exit 1
`
	e := testEncoder(fakeCapture(t, script))
	var mu sync.Mutex
	var formats int
	e.OnCursor = func(ev cursor.Event) {
		if f, ok := ev.(cursor.Format); ok && f.Width == 1280 && f.Height == 720 {
			mu.Lock()
			formats++
			mu.Unlock()
		}
	}
	st := backend.Stream{Node: 1, Width: 640, Height: 480, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	frames := 0
	err := e.Run(ctx, st, func(Info) {}, func(Frame) error {
		frames++
		e.ResendCursor()
		return nil
	})
	if !errors.Is(err, ErrCaptureBroken) || !strings.Contains(err.Error(), "3 times") {
		t.Fatalf("%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if frames < 3 || formats != 6 {
		t.Fatalf("frames=%d formats=%d (2 per run: at start and on resend)", frames, formats)
	}
}

// Failures of y2-capture itself do not blame VA-API (it is y2-capture that is not usable). GStreamer element errors
// do blame VA-API
func TestRunCaptureFailureDoesNotBlameVA(t *testing.T) {
	st := backend.Stream{Node: 1, Width: 1280, Height: 720, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := testEncoderChoice(fakeCapture(t, "echo 'y2-capture: cannot connect to PipeWire' >&2; exit 1\n"), Auto)
	var encs []string
	err := e.Run(ctx, st, func(i Info) { encs = append(encs, i.Encoder) }, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) || e.vaBroke || len(encs) != 1 || !strings.HasPrefix(encs[0], "va") {
		t.Fatalf("err=%v vaBroke=%v encs=%v", err, e.vaBroke, encs)
	}
	e = testEncoderChoice(fakeCapture(t, "echo 'y2-capture: GStreamer error (vah264lpenc0): failed' >&2; exit 1\n"), Auto)
	encs = nil
	err = e.Run(ctx, st, func(i Info) { encs = append(encs, i.Encoder) }, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) || !e.vaBroke || len(encs) != 2 || encs[1] != "x264enc" {
		t.Fatalf("err=%v vaBroke=%v encs=%v", err, e.vaBroke, encs)
	}
}

// SetEmbed: sends the embed command to the running y2-capture, and carries it over with --embed on restart
func TestRunCaptureEmbed(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	// Record the arguments, output 2 AUs, and record the commands on standard input.
	// Exit abnormally on embed 1 (to force a restart)
	script := `echo "args $*" >> ` + logf + `
cat ` + framedAUs(t, 2) + `
while read -r -t 5 line; do
  echo "cmd $line" >> ` + logf + `
  [ "$line" = "embed 1" ] && exit 1
done
exit 0
`
	e := testEncoder(fakeCapture(t, script))
	st := backend.Stream{Node: 1, Width: 640, Height: 480, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	first := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		done <- e.Run(ctx, st, func(Info) {}, func(Frame) error {
			select {
			case first <- struct{}{}:
			default:
			}
			return nil
		})
	}()
	select {
	case <-first:
	case <-time.After(10 * time.Second):
		t.Fatal("the first frame did not arrive")
	}
	e.SetEmbed(true)
	e.SetEmbed(true) // the same value is not repeated
	deadline := time.Now().Add(15 * time.Second)
	var log string
	for time.Now().Before(deadline) {
		b, _ := os.ReadFile(logf)
		log = string(b)
		if strings.Count(log, "args ") >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	lines := strings.Split(strings.TrimSpace(log), "\n")
	if len(lines) < 3 || strings.HasPrefix(lines[0], "args --embed") || lines[1] != "cmd embed 1" ||
		!strings.HasPrefix(lines[2], "args --embed --node 1 ") {
		t.Fatalf("log:\n%s", log)
	}
	if strings.Count(log, "cmd embed 1") != 1 {
		t.Fatalf("the same command was repeated:\n%s", log)
	}
	if !e.Embed() {
		t.Fatal("Embed() is false")
	}
}
