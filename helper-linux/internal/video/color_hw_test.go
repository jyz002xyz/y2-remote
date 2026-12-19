package video

// Color shift tests on real hardware (GPU). Run only with Y2_VA_COLORTEST=1 (scripts/colortest-helper-linux.sh).
//
// A known pattern (colors; every pixel has a different color) is encoded with the same pipeline as the helper
// (PipelineFrom; only the source is videotestsrc instead of pipewiresrc), decoded back with ffmpeg's software decoder,
// and compared pixel by pixel with the pattern before encoding. If the chroma plane or rows shift, most pixels have
// clearly wrong colors (75-100% in the 2026-12-15 measurements; 0-5% without a shift).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
)

// Maximum ratio of pixels with clearly wrong colors (a difference above 40 in any channel)
const colorBadLimit = 0.10

func TestVAColorHardware(t *testing.T) {
	if os.Getenv("Y2_VA_COLORTEST") != "1" {
		t.Skip("runs only with Y2_VA_COLORTEST=1 (needs a real GPU, gst-launch-1.0 and ffmpeg)")
	}
	for _, tool := range []string{"gst-launch-1.0", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s not found", tool)
		}
	}
	sizes := []string{"1280x720", "1536x960", "1280x768", "1920x1080", "1440x900", "1360x768", "1360x720"}
	if s := os.Getenv("Y2_VA_COLORTEST_SIZES"); s != "" {
		sizes = strings.Fields(s)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &Encoder{Choice: Auto, Has: HasElement, Log: log}
	dir := t.TempDir()
	for _, s := range sizes {
		var w, h int
		if _, err := fmt.Sscanf(s, "%dx%d", &w, &h); err != nil {
			t.Fatalf("invalid size format: %q", s)
		}
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			t.Fatal(err)
		}
		bad := colorCheck(t, dir, elem, conv, w, h)
		t.Logf("%dx%d: %s %s pixels with clearly wrong colors %.1f%%", w, h, elem, orDash(conv), bad*100)
		if bad > colorBadLimit {
			t.Errorf("%dx%d (%s %s): %.1f%% of pixels have clearly wrong colors (chroma plane or rows shifted)", w, h, elem, orDash(conv), bad*100)
		}
		// For comparison, also measure the VA-API path that was not chosen (not a failure; records that the shifting
		// path does shift)
		if strings.HasPrefix(elem, "va") {
			for _, other := range []string{ConvCPU, ConvGPU} {
				if other != conv {
					t.Logf("    for reference: %s %s gives %.1f%%", elem, other, colorCheck(t, dir, elem, other, w, h)*100)
				}
			}
		}
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// colorCheck encodes and decodes a w x h pattern and returns the ratio of pixels with clearly wrong colors.
func colorCheck(t *testing.T, dir, elem, conv string, w, h int) float64 {
	t.Helper()
	// Pass through identity sync=true as right after pipewiresrc (the same order as Pipeline)
	src := []string{"videotestsrc", "num-buffers=6", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d,framerate=30/1", w, h), "!", "identity", "sync=true"}
	args := PipelineFrom(src, elem, conv, w, h, Params{FPS: 30, BitrateKbps: 8000})
	var stream, stderr bytes.Buffer
	cmd := exec.Command("gst-launch-1.0", args...)
	cmd.Stdout, cmd.Stderr = &stream, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%dx%d %s %s: encoding failed: %v %s", w, h, elem, conv, err, stderr.String())
	}
	h264 := filepath.Join(dir, "s.h264")
	if err := os.WriteFile(h264, stream.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// Extract the 4th frame as BGRx (4 bytes per pixel, no row padding)
	dec, err := exec.Command("ffmpeg", "-v", "error", "-i", h264, "-vf", `select=eq(n\,3)`, "-frames:v", "1",
		"-f", "rawvideo", "-pix_fmt", "bgr0", "-").Output()
	if err != nil {
		t.Fatalf("%dx%d: decoding failed: %v", w, h, err)
	}
	ref, err := exec.Command("gst-launch-1.0", "-q", "videotestsrc", "num-buffers=1", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d", w, h), "!", "fdsink", "fd=1").Output()
	if err != nil {
		t.Fatalf("%dx%d: cannot create the reference pattern: %v", w, h, err)
	}
	if len(dec) != w*h*4 || len(ref) != w*h*4 {
		t.Fatalf("%dx%d: size mismatch (decoded %d, reference %d bytes)", w, h, len(dec), len(ref))
	}
	bad, n := 0, 0
	for i := 0; i < len(ref); i += 4 * 7 {
		for k := 0; k < 3; k++ {
			d := int(ref[i+k]) - int(dec[i+k])
			if d > 40 || d < -40 {
				bad++
				break
			}
		}
		n++
	}
	return float64(bad) / float64(n)
}

// TestCaptureColorHardware checks that colors and rows do not shift on the y2-capture path either (PipeWire ->
// y2-capture's appsrc -> Downstream). Runs only when Y2_CAPTURE_COLORTEST holds the y2-capture path
// (scripts/colortest-helper-linux.sh --capture).
// A known pattern is fed into PipeWire with pipewiresink (as a provider) and read by y2-capture (the screen is not
// touched).
func TestCaptureColorHardware(t *testing.T) {
	bin := os.Getenv("Y2_CAPTURE_COLORTEST")
	if bin == "" {
		t.Skip("runs only with Y2_CAPTURE_COLORTEST=<path of y2-capture> (needs a real GPU and PipeWire)")
	}
	for _, tool := range []string{"gst-launch-1.0", "ffmpeg", "pw-dump"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s not found", tool)
		}
	}
	sizes := []string{"1280x720", "1536x960", "1280x768", "1920x1080", "1440x900", "1360x768", "1360x720"}
	if s := os.Getenv("Y2_VA_COLORTEST_SIZES"); s != "" {
		sizes = strings.Fields(s)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := &Encoder{Choice: Auto, Has: HasElement, Log: log}
	dir := t.TempDir()
	for _, s := range sizes {
		var w, h int
		if _, err := fmt.Sscanf(s, "%dx%d", &w, &h); err != nil {
			t.Fatalf("invalid size format: %q", s)
		}
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			t.Fatal(err)
		}
		bad := captureColorCheck(t, bin, dir, elem, conv, w, h)
		t.Logf("%dx%d (y2-capture): %s %s pixels with clearly wrong colors %.1f%%", w, h, elem, orDash(conv), bad*100)
		if bad > colorBadLimit {
			t.Errorf("%dx%d (y2-capture, %s %s): %.1f%% of pixels have clearly wrong colors", w, h, elem, orDash(conv), bad*100)
		}
	}
}

func captureColorCheck(t *testing.T, bin, dir, elem, conv string, w, h int) float64 {
	t.Helper()
	name := fmt.Sprintf("y2-colortest-%d-%dx%d", os.Getpid(), w, h)
	prov := exec.Command("gst-launch-1.0", "-q", "videotestsrc", "is-live=true", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d,framerate=30/1", w, h), "!",
		"pipewiresink", "mode=provide", "stream-properties=props,media.class=Video/Source,node.name="+name)
	if err := prov.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prov.Process.Kill(); _ = prov.Wait() }()
	var node uint32
	for i := 0; i < 50 && node == 0; i++ {
		time.Sleep(100 * time.Millisecond)
		node = pwNodeByName(t, name)
	}
	if node == 0 {
		t.Fatalf("provider node %s not found", name)
	}
	st := backend.Stream{Node: node, Width: w, Height: h, CursorMetadata: true}
	cmd := exec.Command(bin, CaptureArgs(elem, conv, st, Params{FPS: 30, BitrateKbps: 8000})...)
	var stream, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stream, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer devnull.Close()
	cmd.ExtraFiles = []*os.File{devnull} // discard fd 3 (cursor)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%dx%d: y2-capture: %v %s", w, h, err, stderr.String())
	}
	// Strip the --framed headers to get an H.264 byte stream
	var es []byte
	hdr := make([]byte, framedHeader)
	for {
		au, _, err := readFramed(&stream, hdr)
		if err != nil {
			break
		}
		es = append(es, au...)
	}
	f := filepath.Join(dir, "c.h264")
	if err := os.WriteFile(f, es, 0o600); err != nil {
		t.Fatal(err)
	}
	dec, err := exec.Command("ffmpeg", "-v", "error", "-i", f, "-vf", `select=eq(n\,10)`, "-frames:v", "1",
		"-f", "rawvideo", "-pix_fmt", "bgr0", "-").Output()
	if err != nil {
		t.Fatalf("%dx%d: decoding failed: %v", w, h, err)
	}
	ref, err := exec.Command("gst-launch-1.0", "-q", "videotestsrc", "num-buffers=1", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d", w, h), "!", "fdsink", "fd=1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(dec) != w*h*4 || len(ref) != w*h*4 {
		t.Fatalf("%dx%d: size mismatch (decoded %d, reference %d bytes; %s)", w, h, len(dec), len(ref), stderr.String())
	}
	bad, n := 0, 0
	for i := 0; i < len(ref); i += 4 * 7 {
		for k := 0; k < 3; k++ {
			d := int(ref[i+k]) - int(dec[i+k])
			if d > 40 || d < -40 {
				bad++
				break
			}
		}
		n++
	}
	return float64(bad) / float64(n)
}

// pwNodeByName looks up the ID of the node with the given node.name in pw-dump (0 if none).
func pwNodeByName(t *testing.T, name string) uint32 {
	out, err := exec.Command("pw-dump").Output()
	if err != nil {
		return 0
	}
	var objs []struct {
		ID   uint32 `json:"id"`
		Type string `json:"type"`
		Info struct {
			Props map[string]any `json:"props"`
		} `json:"info"`
	}
	if err := json.Unmarshal(out, &objs); err != nil {
		t.Logf("cannot parse pw-dump: %v", err)
		return 0
	}
	for _, o := range objs {
		if o.Type == "PipeWire:Interface:Node" && o.Info.Props["node.name"] == name {
			return o.ID
		}
	}
	return 0
}
