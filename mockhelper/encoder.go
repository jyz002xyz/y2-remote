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

// VideoParams は ffmpeg に渡す映像パラメータ。
type VideoParams struct {
	Width, Height, FPS int
}

// level は解像度と fps に見合う H.264 レベルを返す（720p30 までは 3.1）。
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
	gop := strconv.Itoa(2 * p.FPS) // 30fps なら GOP 60
	return []string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-re", "-f", "lavfi", "-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", p.Width, p.Height, p.FPS),
		"-c:v", "libx264", "-profile:v", "baseline", "-level:v", p.level(),
		"-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p",
		"-g", gop, "-keyint_min", gop, "-sc_threshold", "0", "-bf", "0",
		// aud=1: アクセスユニット境界を AUD で示す / repeat-headers=1: IDR ごとに SPS/PPS を付ける
		"-x264-params", "aud=1:repeat-headers=1",
		"-f", "h264", "-",
	}
}

// AccessUnit は 1 フレーム分の Annex-B バイト列。
type AccessUnit struct {
	Data     []byte
	Keyframe bool
}

// Encoder は ffmpeg を子プロセスとして動かし、アクセスユニット単位で out に送る。
// Restart で ffmpeg を起動し直すと、次に出るフレームは必ず IDR になる（キーフレーム要求への応答）。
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

// Params は現在の映像パラメータを返す。
func (e *Encoder) Params() VideoParams {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.params
}

// RequestKeyframe は次の IDR を早めるため ffmpeg を再起動する。起動直後（1 秒以内）なら何もしない。
func (e *Encoder) RequestKeyframe() {
	e.mu.Lock()
	recent := time.Since(e.startedAt) < time.Second
	e.mu.Unlock()
	if recent {
		e.log.Debug("起動直後なのでキーフレーム要求は不要（最初のフレームが IDR）")
		return
	}
	e.restart()
}

// SetParams は映像パラメータを変えて再起動する。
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

// Run は ctx が終わるか out がエラーを返すまで ffmpeg を動かし続ける。
func (e *Encoder) Run(ctx context.Context) error {
	for {
		select {
		case <-e.restartCh: // 起動前に溜まった要求は捨てる（起動直後は IDR）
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
			e.log.Warn("ffmpeg が終了しました。再起動します", "err", err)
		}
		select {
		case <-e.restartCh:
			e.log.Info("ffmpeg を再起動します（キーフレーム要求またはパラメータ変更）")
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
	e.log.Info("ffmpeg を起動しました", "size", fmt.Sprintf("%dx%d", p.Width, p.Height), "fps", p.FPS, "level", p.level())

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
			break // 途中で終わった最後のアクセスユニットは不完全な可能性があるので捨てる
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

// ---- Annex-B の分割 ----

// maxAU を超えるアクセスユニットは異常として捨てる（IPC の上限 8 MiB より十分小さく）。
const maxAU = 4 << 20

// auSplitter は Annex-B ストリームを AUD（NAL type 9）の位置でアクセスユニットに分割する。
type auSplitter struct {
	buf  []byte
	scan int // 次に探索を始める位置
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
			start-- // 4 バイトのスタートコード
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

// nextAUD は from 以降で「00 00 01 + AUD」の 00 00 01 の位置を返す。
func nextAUD(b []byte, from int) int {
	for i := from; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 && b[i+3]&0x1f == 9 {
			return i
		}
	}
	return -1
}

// hasIDR はアクセスユニットに IDR スライス（NAL type 5）が含まれるかを返す。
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
