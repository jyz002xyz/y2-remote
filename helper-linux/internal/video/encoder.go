// Package video encodes a PipeWire stream to H.264 with a GStreamer child process (gst-launch-1.0) and delivers it
// one access unit at a time.
//
// The encoder is chosen automatically: VA-API (vah264enc, or vah264lpenc if that is missing) if usable, otherwise
// x264enc. If the VA-API pipeline fails before producing its first frame, x264enc is used from then on (for
// environments where the GPU cannot be used, such as headless sessions).
//
// Keyframe requests: the GOP equals the fps (1 second), so an IDR arrives within 1 second from any point in time.
// Restarting the pipeline is not used: it requires reconnecting to PipeWire, which is slow (hundreds of ms or more)
// and interrupts the video. h264parse (config-interval=-1) attaches SPS/PPS to IDRs.
//
// VA-API color conversion paths (investigated 2026-12-15; docs/ARCHITECTURE.md): in this environment (GStreamer
// 1.28.2 va, iHD 26.1.2, Ice Lake), uploading a system memory image to a VA surface and passing it to the encoder
// shifts colors or rows depending on the size.
//   - Converting to NV12 with videoconvert: when the height rounded up to a multiple of 16 differs from the height
//     rounded up to a multiple of 32 (720, 712, 900, 1200, ...), the chroma plane (UV) shifts down by e.g. 32 rows
//     (a double image where only the color is shifted down)
//   - Uploading BGRx to a VA surface and converting to NV12 with vapostproc (GPU): rows shift under the same
//     condition on the width (1360, 1680, 1200, ...)
//
// So if the width does not hit the condition, the latter is used (vapostproc; lower CPU load and accurate colors); if
// the width hits it but the height does not, the former; if both hit it, VA-API is not used (x264enc). Measured at
// 1280x768: CPU is about 16% of one core with vapostproc and about 24% with videoconvert (converting every frame at
// 30 fps). Pixels with clearly wrong colors: 0.0% with vapostproc, 2.3% with videoconvert
//
// Encoder output latency (investigated 2026-12-15; docs/ARCHITECTURE.md): the VA-API encoder queries the upstream
// latency only once, when the input format is fixed, and if the source is not live it holds output back by up to 4
// frames (a new frame does not come out until the next input arrives; while the screen is static, that is every
// 100ms resend). pipewiresrc answers "not live" until the stream starts, and the query arrives before that. So an
// identity sync=true is placed right after pipewiresrc (identity with sync=true always answers the query as live).
// x264enc (tune=zerolatency) does not make this decision, but uses the same pipeline
//
// y2-capture (2026-12-15; docs/ARCHITECTURE.md): when the stream delivers the cursor as metadata
// (Stream.CursorMetadata), y2-capture (capture/, a C program) is started instead of gst-launch-1.0 and pipewiresrc.
// y2-capture reads PipeWire, passes the pixels through appsrc (live, capture timestamps, resent every 100ms) to the
// rest of the pipeline built here (conversion and encoding), and writes the cursor shape and position to fd 3
// (internal/cursor). When y2-capture is not usable (it ends before producing the first frame, or crashes several times
// in a short time), ErrCaptureBroken is returned and the caller falls back to drawing the cursor into the video
// (cursor-mode=embedded with gst-launch-1.0)
package video

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/h264"
)

// Encoder kinds (values of -encoder)
const (
	Auto = "auto"
	VA   = "va"
	X264 = "x264"
)

// Params are the video parameters.
type Params struct {
	FPS         int // output fps (fixed with videorate on the pipewiresrc path; on the y2-capture path y2-capture evens it out by resending frames)
	BitrateKbps int // target bitrate of x264enc (not used by vah264lpenc, which supports only CQP)
	MaxWidth    int // if greater than 0, widths above this are scaled down (keeping the aspect ratio)
}

// OutputSize computes the encoded size (even numbers) from the stream size.
func OutputSize(w, h int, p Params) (int, int) {
	if p.MaxWidth > 0 && w > p.MaxWidth {
		h = h * p.MaxWidth / w
		w = p.MaxWidth
	}
	return w &^ 1, h &^ 1
}

// Color conversion paths with VA-API
const (
	ConvCPU = "videoconvert" // convert to NV12 with videoconvert (CPU) before passing it on
	ConvGPU = "vapostproc"   // upload BGRx to a VA surface and convert to NV12 with vapostproc (GPU)
)

// aligned16Is32 reports whether n rounded up to a multiple of 16 equals n rounded up to a multiple of 32.
func aligned16Is32(n int) bool { return (n+15)&^15 == (n+31)&^31 }

// VAConvert decides the color conversion path to the VA-API encoder from the output size (see the package
// documentation). Returns an empty string if there is no safe path (VA-API is not used then).
func VAConvert(w, h int, hasPostproc bool) string {
	switch {
	case hasPostproc && aligned16Is32(w):
		return ConvGPU
	case aligned16Is32(h):
		return ConvCPU
	}
	return ""
}

// Pipeline builds the gst-launch-1.0 arguments. elem is the encoder element name (x264enc, vah264lpenc, ...), and
// conv is the color conversion path with VA-API (ConvCPU / ConvGPU; not used with x264enc).
func Pipeline(elem, conv string, st backend.Stream, p Params) []string {
	w, h := OutputSize(st.Width, st.Height, p)
	src := []string{"pipewiresrc"}
	if st.Remote != nil {
		src = append(src, "fd=3") // first entry of ExtraFiles
	}
	// keepalive-time: no frames arrive while the screen does not change, so have the last frame resent every 100ms
	src = append(src, fmt.Sprintf("path=%d", st.Node), "do-timestamp=true", "keepalive-time=100")
	// identity sync=true: always answer downstream (encoder) latency queries as live (see the package documentation).
	// Frame timestamps are capture times (do-timestamp) that have already passed, so no waiting for synchronization
	// happens
	src = append(src, "!", "identity", "sync=true")
	return PipelineFrom(src, elem, conv, w, h, p)
}

// PipelineFrom builds the arguments after the video source (src: gst-launch-1.0 elements and arguments)
// (the color shift tests use videotestsrc instead of pipewiresrc).
func PipelineFrom(src []string, elem, conv string, w, h int, p Params) []string {
	args := []string{"-q", "-e"}
	args = append(args, src...)
	args = append(args, "!")
	return append(args, Downstream(elem, conv, w, h, p)...)
}

// CaptureArgs builds the y2-capture arguments. Cursor messages go to fd 3 (first entry of ExtraFiles), and the
// PipeWire connection (the portal fd), if any, is fd 4.
//
// Plan R of 2026-12-16: the rest of the pipeline (CaptureDownstream) has no videorate. videorate does not output the
// latest frame until the next input arrives, so when the screen stops changing, the last change is delayed until the
// next resend. Instead, conversion and encoding are split with appsink name=y2mid and appsrc name=y2enc, and
// y2-capture evens out the fps between them (a converted frame is passed on immediately, and if no new one arrives
// within one frame interval, the last converted frame is passed again by reference, without converting it again).
// The receiver (the browser) delays display when frame intervals are uneven (dropping to 10 fps while static added
// about 70 ms from reception to display), so it stays at 30 fps even while static. The output is received with
// --framed (each unit prefixed with its length and PTS; readFramed), so an access unit is complete without waiting for
// the next one. --idr-ms is the maximum keyframe interval (1 second, the same as key-int-max when the rate is even).
func CaptureArgs(elem, conv string, st backend.Stream, p Params) []string {
	w, h := OutputSize(st.Width, st.Height, p)
	args := []string{"--node", strconv.FormatUint(uint64(st.Node), 10), "--cursor-fd", "3",
		"--fps", strconv.Itoa(p.FPS), "--keepalive-ms", "100", "--framed", "--idr-ms", "1000"}
	if st.Resizable {
		args = append(args, "--size", fmt.Sprintf("%dx%d", st.Width, st.Height))
	}
	if st.Remote != nil {
		args = append(args, "--pw-fd", "4")
	}
	args = append(args, "--")
	return append(args, CaptureDownstream(elem, conv, w, h, p)...)
}

// CaptureDownstream is the rest of the pipeline on the y2-capture path (conversion, encoding, appsink name=y2out).
// It has no videorate and no framerate (see CaptureArgs).
func CaptureDownstream(elem, conv string, w, h int, p Params) []string {
	return downstream(elem, conv, w, h, p, false)
}

// Downstream is the chain of elements that takes raw video (in the screen's format) and writes H.264 to fd 1
// (conversion, videorate, encoding, fdsink). Used on the pipewiresrc path (when y2-capture is not usable).
func Downstream(elem, conv string, w, h int, p Params) []string {
	return downstream(elem, conv, w, h, p, true)
}

func downstream(elem, conv string, w, h int, p Params, rate bool) []string {
	var enc []string
	raw := []string{"videoconvert", "!", "videoscale", "!", "videorate", "!",
		fmt.Sprintf("video/x-raw,format=I420,width=%d,height=%d,framerate=%d/1", w, h, p.FPS), "!"}
	if !rate {
		raw = []string{"videoconvert", "!", "videoscale", "!", fmt.Sprintf("video/x-raw,format=I420,width=%d,height=%d", w, h), "!"}
	}
	if strings.HasPrefix(elem, "va") {
		// vah264lpenc on Ice Lake supports only CQP rate control. No B-frames and one reference frame for low latency
		enc = []string{elem, fmt.Sprintf("key-int-max=%d", p.FPS), "b-frames=0", "ref-frames=1"}
		if conv == ConvGPU {
			// Upload BGRx (the screen's format; videoconvert passes it through if PipeWire delivers BGRx) to a VA surface
			// and scale and convert to NV12 with vapostproc. The videorate that evens out the fps goes after it (if the
			// resent frames while static were raised to 30 fps before uploading, upload and conversion would triple;
			// videorate only duplicates references to VA surfaces)
			raw = []string{"videoconvert", "!", "video/x-raw,format=BGRx", "!", "vapostproc", "!",
				fmt.Sprintf("video/x-raw(memory:VAMemory),format=NV12,width=%d,height=%d", w, h), "!", "videorate", "!",
				fmt.Sprintf("video/x-raw(memory:VAMemory),framerate=%d/1", p.FPS), "!"}
			if !rate {
				raw = raw[:len(raw)-4]
			}
		} else if rate {
			raw[len(raw)-2] = fmt.Sprintf("video/x-raw,format=NV12,width=%d,height=%d,framerate=%d/1", w, h, p.FPS)
		} else {
			raw[len(raw)-2] = fmt.Sprintf("video/x-raw,format=NV12,width=%d,height=%d", w, h)
		}
	} else {
		enc = []string{elem, "tune=zerolatency", "speed-preset=ultrafast",
			fmt.Sprintf("key-int-max=%d", p.FPS), fmt.Sprintf("bitrate=%d", p.BitrateKbps)}
	}
	var args []string
	args = append(args, raw...)
	if !rate {
		// Between conversion and encoding (y2-capture connects them and evens out the fps)
		args = append(args, "appsink", "name=y2mid", "appsrc", "name=y2enc", "!")
	}
	args = append(args, enc...)
	args = append(args, "!", "video/x-h264,profile=constrained-baseline", "!",
		"h264parse", "config-interval=-1", "!", "video/x-h264,stream-format=byte-stream,alignment=au", "!")
	if rate {
		return append(args, "fdsink", "fd=1", "sync=false")
	}
	return append(args, "appsink", "name=y2out")
}

// Frame is one access unit.
type Frame struct {
	Data     []byte
	Keyframe bool
	PTSMicro uint64
}

// Info is the encoder in use and the video size (reported with video_info).
type Info struct {
	Encoder       string
	Width, Height int
	FPS           int
	// ScreenWidth and ScreenHeight are the size of the screen being captured (Resize changes it)
	ScreenWidth, ScreenHeight int
}

// Encoder keeps gst-launch-1.0 running (y2-capture for streams that deliver the cursor as metadata).
type Encoder struct {
	Gst     string // path of gst-launch-1.0
	Capture string // path of y2-capture (used when Stream.CursorMetadata is set)
	Choice  string // Auto / VA / X264
	Params  Params
	Log     *slog.Logger
	// Has checks whether a GStreamer element exists (replaced in tests)
	Has func(elem string) bool
	// OnCursor receives the cursor messages from y2-capture (internal/cursor). If nil, they are dropped
	OnCursor func(cursor.Event)

	mu      sync.Mutex
	vaBroke bool   // VA-API was not usable
	lastPTS uint64 // last PTS sent (microseconds; keeps increasing across restarts and path switches)
	havePTS bool
	ctl     io.Writer // standard input of the running y2-capture (to send commands), or nil
	embed   bool      // have y2-capture overlay the cursor on the video (SetEmbed; carried over across restarts)

	want    [2]int             // size asked for with Resize (zero: the stream's own)
	again   context.CancelFunc // ends the running y2-capture so that it starts again with want (Stream.Resizable only)
	resized bool               // want changed since the running one started
}

// Resize sets the size of a virtual monitor that takes the size its reader asks for (Stream.Resizable): y2-capture is
// started again with it. The Mutter session (input, clipboard, the applications' windows) stays. Before Run, it sets
// the size to start with. Other streams ignore it.
func (e *Encoder) Resize(w, h int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.want == [2]int{w, h} {
		return
	}
	e.want, e.resized = [2]int{w, h}, true
	if e.again != nil {
		e.again()
	}
}

// SetEmbed switches whether y2-capture overlays the cursor on the video (the helper's "draw into the video" mode).
// If it is running, the command is sent at once; on restart it is carried over with --embed (the connection is not
// dropped; stage 4).
func (e *Encoder) SetEmbed(on bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.embed == on {
		return
	}
	e.embed = on
	if e.ctl != nil {
		_, _ = io.WriteString(e.ctl, embedCommand(on)+"\n")
	}
}

// Embed returns the value set with SetEmbed.
func (e *Encoder) Embed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.embed
}

func embedCommand(on bool) string {
	if on {
		return "embed 1"
	}
	return "embed 0"
}

// ErrCaptureBroken means y2-capture is not usable (it ends before producing the first frame, or crashes several times
// in a short time). The caller falls back to drawing the cursor into the video.
var ErrCaptureBroken = errors.New("y2-capture is not usable")

// captureCrashLimit, captureCrashWindow: if it crashes this many times within this period, y2-capture is considered
// not usable
const (
	captureCrashLimit  = 3
	captureCrashWindow = time.Minute
)

// RequestKeyframe makes the running y2-capture turn the next frame into a keyframe (the client's keyframe request).
// Does nothing on the pipewiresrc path (an IDR arrives every GOP = 1 second).
func (e *Encoder) RequestKeyframe() {
	e.Command("keyframe")
}

// ResendCursor makes the running y2-capture send the current format, shape and state again (when a new client
// connects).
func (e *Encoder) ResendCursor() {
	e.Command("resend")
}

// Command sends one command line to the running y2-capture (does nothing if it is not running).
func (e *Encoder) Command(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctl != nil {
		_, _ = io.WriteString(e.ctl, line+"\n")
	}
}

// HasElement checks with gst-inspect-1.0 whether an element exists.
func HasElement(elem string) bool {
	return exec.Command("gst-inspect-1.0", "--exists", elem).Run() == nil
}

// Pick decides the encoder element name and, with VA-API, the color conversion path for an output size of w x h.
// Returns an error if nothing is usable.
func (e *Encoder) Pick(w, h int) (elem, conv string, err error) {
	e.mu.Lock()
	vaBroke := e.vaBroke
	e.mu.Unlock()
	va := ""
	for _, el := range []string{"vah264enc", "vah264lpenc"} {
		if e.Has(el) {
			va = el
			break
		}
	}
	if va != "" {
		conv = VAConvert(w, h, e.Has("vapostproc"))
	}
	switch e.Choice {
	case VA:
		if va == "" {
			return "", "", errors.New("no VA-API H.264 encoder (vah264enc / vah264lpenc)")
		}
		if conv == "" {
			return "", "", fmt.Errorf("at %dx%d VA-API video has shifted colors or rows (the width and height rounded up to multiples of 16 and 32 differ, "+
				"and vapostproc is missing or the width hits the condition too); use -encoder auto or x264", w, h)
		}
		return va, conv, nil
	case X264:
		if !e.Has("x264enc") {
			return "", "", errors.New("x264enc not found (gstreamer1.0-plugins-ugly)")
		}
		return "x264enc", "", nil
	default:
		if va != "" && !vaBroke && conv != "" {
			return va, conv, nil
		}
		if va != "" && !vaBroke {
			e.Log.Warn("VA-API video would have shifted colors or rows at this size; using x264enc", "size", fmt.Sprintf("%dx%d", w, h))
		}
		if e.Has("x264enc") {
			return "x264enc", "", nil
		}
		return "", "", errors.New("no H.264 encoder (see scripts/setup-helper-linux.sh)")
	}
}

// Run keeps the encoder running until ctx ends or out returns an error (if it crashes, it is restarted after 1
// second). onInfo is called every time the encoder starts.
func (e *Encoder) Run(ctx context.Context, st backend.Stream, onInfo func(Info), out func(Frame) error) error {
	if e.Has == nil {
		e.Has = HasElement
	}
	useCapture := st.CursorMetadata
	if useCapture && e.Capture == "" {
		return fmt.Errorf("%w (no path given)", ErrCaptureBroken)
	}
	var crashes []time.Time
	for {
		rctx, cancel := context.WithCancel(ctx)
		e.mu.Lock()
		e.again, e.resized = nil, false // (the sharing before this one may have ended right after a Resize)
		if st.Resizable {
			if e.want != ([2]int{}) {
				st.Width, st.Height = e.want[0], e.want[1]
			}
			e.again = cancel
		}
		e.mu.Unlock()
		w, h := OutputSize(st.Width, st.Height, e.Params)
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			cancel()
			return err
		}
		onInfo(Info{Encoder: elem, Width: w, Height: h, FPS: e.Params.FPS, ScreenWidth: st.Width, ScreenHeight: st.Height})
		n, err := e.runOnce(rctx, elem, conv, st, out)
		cancel()
		if ctx.Err() != nil {
			return nil
		}
		var oe outError
		if errors.As(err, &oe) {
			return oe.error
		}
		e.mu.Lock()
		resized := e.resized
		e.mu.Unlock()
		if resized && st.Resizable {
			continue
		}
		// On the y2-capture path, VA-API is suspected only on GStreamer element errors ("GStreamer error" in the
		// y2-capture log), so failures of PipeWire or of y2-capture itself do not disable VA-API
		vaSuspect := !useCapture || strings.Contains(err.Error(), "GStreamer error")
		if n == 0 && strings.HasPrefix(elem, "va") && e.Choice == Auto && vaSuspect {
			e.mu.Lock()
			e.vaBroke = true
			e.mu.Unlock()
			e.Log.Warn("VA-API encoder exited before producing the first frame; using x264enc from now on", "encoder", elem, "err", err)
			continue
		}
		if useCapture {
			if n == 0 {
				return fmt.Errorf("%w (exited before producing the first frame: %v)", ErrCaptureBroken, err)
			}
			now := time.Now()
			crashes = append(crashes, now)
			for len(crashes) > 0 && now.Sub(crashes[0]) > captureCrashWindow {
				crashes = crashes[1:]
			}
			if len(crashes) >= captureCrashLimit {
				return fmt.Errorf("%w (exited %d times within %v; last: %v)", ErrCaptureBroken, len(crashes), captureCrashWindow, err)
			}
		}
		e.Log.Warn("GStreamer exited; restarting in 1 second", "encoder", elem, "frames", n, "capture", useCapture, "err", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

type outError struct{ error }

func (e *Encoder) runOnce(ctx context.Context, elem, conv string, st backend.Stream, out func(Frame) error) (int, error) {
	var cmd *exec.Cmd
	var args []string
	var curR *os.File
	embedArg := false
	if st.CursorMetadata {
		args = CaptureArgs(elem, conv, st, e.Params)
		e.mu.Lock()
		embedArg = e.embed
		e.mu.Unlock()
		if embedArg {
			args = append([]string{"--embed"}, args...)
		}
		cmd = exec.CommandContext(ctx, e.Capture, args...)
		r, w, err := os.Pipe()
		if err != nil {
			return 0, err
		}
		curR = r
		defer r.Close()
		cmd.ExtraFiles = []*os.File{w}
		if st.Remote != nil {
			cmd.ExtraFiles = append(cmd.ExtraFiles, st.Remote)
		}
		defer w.Close()
	} else {
		args = Pipeline(elem, conv, st, e.Params)
		cmd = exec.CommandContext(ctx, e.Gst, args...)
		if st.Remote != nil {
			cmd.ExtraFiles = []*os.File{st.Remote}
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	var stdin io.WriteCloser
	if st.CursorMetadata {
		// Standard input is the command channel to y2-capture. Closing it ends y2-capture
		if stdin, err = cmd.StdinPipe(); err != nil {
			return 0, err
		}
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	if st.CursorMetadata {
		cmd.ExtraFiles[0].Close() // only the child holds the write end (the read end gets EOF when the child exits)
		e.mu.Lock()
		e.ctl = stdin
		if e.embed != embedArg {
			// switched while starting up
			_, _ = io.WriteString(stdin, embedCommand(e.embed)+"\n")
		}
		e.mu.Unlock()
		defer func() {
			e.mu.Lock()
			e.ctl = nil
			e.mu.Unlock()
			_ = stdin.Close()
		}()
		go e.readCursor(curR)
	}
	w, h := OutputSize(st.Width, st.Height, e.Params)
	e.Log.Info("encoder started", "encoder", elem, "convert", conv, "size", fmt.Sprintf("%dx%d", w, h), "fps", e.Params.FPS,
		"node", st.Node, "gop", e.Params.FPS, "capture", st.CursorMetadata)
	e.Log.Debug("pipeline", "args", strings.Join(args, " "))

	n := 0
	var outErr error
	var pt ptsMapper
	emit := func(au []byte, srcPTS uint64) {
		if outErr != nil {
			return
		}
		e.mu.Lock()
		pts := pt.next(e, srcPTS)
		e.mu.Unlock()
		if err := out(Frame{Data: au, Keyframe: h264.HasIDR(au), PTSMicro: pts}); err != nil {
			outErr = outError{err}
			return
		}
		n++
	}
	if st.CursorMetadata {
		// --framed: the length in the header completes one access unit
		hdr := make([]byte, framedHeader)
		for outErr == nil {
			au, pts, rerr := readFramed(stdout, hdr)
			if rerr != nil {
				if errors.Is(rerr, ErrFramed) {
					e.Log.Warn("y2-capture output is corrupt", "err", rerr)
				}
				break
			}
			emit(au, pts)
		}
	} else {
		var sp h264.Splitter
		buf := make([]byte, 256<<10)
		for outErr == nil {
			k, rerr := stdout.Read(buf)
			if k > 0 {
				sp.Push(buf[:k], func(au []byte) { emit(au, framedPTSNone) })
			}
			if rerr != nil {
				break // the last access unit may be incomplete, so it is dropped
			}
		}
	}
	_ = cmd.Process.Kill()
	werr := cmd.Wait()
	if outErr != nil {
		return n, outErr
	}
	if s := bytes.TrimSpace(stderr.Bytes()); len(s) > 0 {
		return n, fmt.Errorf("%v: %s", werr, s)
	}
	if werr == nil {
		werr = io.EOF
	}
	return n, werr
}

// readCursor reads y2-capture's cursor messages and passes them to OnCursor. After an invalid message, the rest is
// read and discarded (the message boundaries are lost; it keeps reading to the end so y2-capture never blocks on
// writing).
func (e *Encoder) readCursor(r io.Reader) {
	for {
		ev, err := cursor.Read(r)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				e.Log.Warn("cannot read cursor information from y2-capture; discarding it from now on", "err", err)
				_, _ = io.Copy(io.Discard, r)
			}
			return
		}
		if e.OnCursor != nil {
			e.OnCursor(ev)
		}
	}
}

type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.n -= k
		_, _ = l.w.Write(p[:k])
	}
	return len(p), nil
}

// ptsMapper decides the PTS (microseconds) of the frames sent (one per start; called with e.mu held).
//   - y2-capture path: the capture time (appsrc do-timestamp; starts at 0 on every start) plus an offset that
//     continues from the previous start
//   - pipewiresrc path (no timestamps): increase by one frame interval each time (videorate keeps the fps constant)
//
// In both cases it is always greater than the previously sent PTS (the gateway turns the difference into the RTP
// timestamp increment).
type ptsMapper struct {
	have bool
	off  int64
}

func (m *ptsMapper) next(e *Encoder, src uint64) uint64 {
	step := uint64(1_000_000 / max(e.Params.FPS, 1))
	var pts uint64
	switch {
	case src == framedPTSNone || src > 1<<62:
		pts = 0
		if e.havePTS {
			pts = e.lastPTS + step
		}
	default:
		if !m.have {
			base := uint64(0)
			if e.havePTS {
				base = e.lastPTS + step
			}
			m.off, m.have = int64(base)-int64(src), true
		}
		pts = uint64(max(int64(src)+m.off, 0))
	}
	if e.havePTS && pts <= e.lastPTS {
		pts = e.lastPTS + 1
	}
	e.lastPTS, e.havePTS = pts, true
	return pts
}
