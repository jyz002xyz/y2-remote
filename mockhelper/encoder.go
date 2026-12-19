package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// VideoParams are the video parameters passed to ffmpeg.
type VideoParams struct {
	Width, Height, FPS int
}

// level returns an H.264 level suitable for the resolution and fps (3.1 up to 720p30).
func (p VideoParams) level() string {
	switch mbps := (p.Width / 16) * (p.Height / 16) * p.FPS; {
	case mbps <= 108000:
		return "3.1"
	case mbps <= 245760:
		return "4.1"
	default:
		return "5.1"
	}
}

func ffmpegArgs(p VideoParams) []string {
	gop := strconv.Itoa(2 * p.FPS) // GOP 60 at 30fps
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", p.Width, p.Height, p.FPS),
		"-c:v", "libx264", "-profile:v", "baseline", "-level:v", p.level(),
		"-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p",
		"-g", gop, "-keyint_min", gop, "-sc_threshold", "0", "-bf", "0",
		// aud=1: mark access unit boundaries with AUDs / repeat-headers=1: attach SPS/PPS to every IDR
		"-x264-params", "aud=1:repeat-headers=1",
		"-f", "h264", "-",
	}
}

// AccessUnit is the Annex-B bytes of one frame.
type AccessUnit struct {
	Data     []byte
	Keyframe bool
}

// Encoder runs ffmpeg as a child process and sends its output to out one access unit at a time.
// After a restart of ffmpeg, the next frame is always an IDR (this is how keyframe requests are answered).
type Encoder struct {
	ffmpeg string
	log    *slog.Logger
	out    func(AccessUnit) error

	mu        sync.Mutex
	params    VideoParams
	cmd       *exec.Cmd
	startedAt time.Time
	restartCh chan struct{}
}

func NewEncoder(ffmpeg string, p VideoParams, log *slog.Logger, out func(AccessUnit) error) *Encoder {
	return &Encoder{ffmpeg: ffmpeg, params: p, log: log, out: out, restartCh: make(chan struct{}, 1)}
}

// Params returns the current video parameters.
func (e *Encoder) Params() VideoParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.params
}

// RequestKeyframe restarts ffmpeg to bring the next IDR forward. It does nothing right after startup (within 1
// second).
func (e *Encoder) RequestKeyframe() {
	e.mu.Lock()
	recent := time.Since(e.startedAt) < time.Second
	e.mu.Unlock()
	if recent {
		e.log.Debug("keyframe request not needed right after startup (the first frame is an IDR)")
		return
	}
	e.restart()
}

// SetParams changes the video parameters and restarts.
func (e *Encoder) SetParams(p VideoParams) {
	e.mu.Lock()
	e.params = p
	e.mu.Unlock()
	e.restart()
}

func (e *Encoder) restart() {
	select {
	case e.restartCh <- struct{}{}:
	default:
	}
	e.mu.Lock()
	if e.cmd != nil && e.cmd.Process != nil {
		_ = e.cmd.Process.Kill()
	}
	e.mu.Unlock()
}

// Run keeps ffmpeg running until ctx is done or out returns an error.
func (e *Encoder) Run(ctx context.Context) error {
	for {
		select {
		case <-e.restartCh: // drop requests queued before startup (the first frame after startup is an IDR)
		default:
		}
		err := e.runOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if _, isOut := err.(outError); isOut {
				return err
			}
			e.log.Warn("ffmpeg exited; restarting", "err", err)
		}
		select {
		case <-e.restartCh:
			e.log.Info("restarting ffmpeg (keyframe request or parameter change)")
		case <-ctx.Done():
			return nil
		case <-time.After(time.Second):
		}
	}
}

type outError struct{ error }

func (e *Encoder) runOnce(ctx context.Context) error {
	p := e.Params()
	cmd := exec.CommandContext(ctx, e.ffmpeg, ffmpegArgs(p)...)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4096}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	e.mu.Lock()
	e.cmd = cmd
	e.startedAt = time.Now()
	e.mu.Unlock()
	e.log.Info("ffmpeg started", "size", fmt.Sprintf("%dx%d", p.Width, p.Height), "fps", p.FPS, "level", p.level())

	var outErr error
	sp := &auSplitter{}
	buf := make([]byte, 64<<10)
	for outErr == nil {
		n, rerr := stdout.Read(buf)
		if n > 0 {
			sp.push(buf[:n], func(au []byte) {
				if outErr == nil {
					if err := e.out(AccessUnit{Data: au, Keyframe: hasIDR(au)}); err != nil {
						outErr = outError{err}
					}
				}
			})
		}
		if rerr != nil {
			break // the last access unit may be incomplete if the stream ended mid-way, so drop it
		}
	}
	_ = cmd.Process.Kill()
	werr := cmd.Wait()
	e.mu.Lock()
	e.cmd = nil
	e.mu.Unlock()
	if outErr != nil {
		return outErr
	}
	if s := bytes.TrimSpace(stderr.Bytes()); len(s) > 0 {
		return fmt.Errorf("%v: %s", werr, s)
	}
	return nil
}

// ---- Annex-B splitting ----

// Access units larger than maxAU are treated as abnormal and dropped (well below the IPC limit of 8 MiB).
const maxAU = 4 << 20

// auSplitter splits an Annex-B stream into access units at AUDs (NAL type 9).
type auSplitter struct {
	buf  []byte
	scan int // position to start the next search from
}

func (s *auSplitter) push(data []byte, emit func([]byte)) {
	s.buf = append(s.buf, data...)
	for {
		p := nextAUD(s.buf, max(s.scan, 1))
		if p < 0 {
			s.scan = max(len(s.buf)-4, 0)
			break
		}
		start := p
		if start > 0 && s.buf[start-1] == 0 {
			start-- // 4-byte start code
		}
		if start > 0 {
			au := make([]byte, start)
			copy(au, s.buf[:start])
			emit(au)
		}
		s.buf = append(s.buf[:0], s.buf[start:]...)
		s.scan = 4
	}
	if len(s.buf) > maxAU {
		s.buf, s.scan = s.buf[:0], 0
	}
}

// nextAUD returns the position of the 00 00 01 of the first "00 00 01 + AUD" at or after from.
func nextAUD(b []byte, from int) int {
	for i := from; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 && b[i+3]&0x1f == 9 {
			return i
		}
	}
	return -1
}

// hasIDR reports whether the access unit contains an IDR slice (NAL type 5).
func hasIDR(au []byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == 5 {
				return true
			}
			i += 2
		}
	}
	return false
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
