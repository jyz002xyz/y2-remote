package video

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
)

// Params are the encoding parameters passed to y2-wincap.
type Params struct {
	FPS         int // 1..60
	BitrateKbps int // 100..50000
	MaxWidth    int // 0 = no limit, otherwise 320..7680 (larger frames are scaled down keeping the aspect ratio)
	// Output selects the monitor: "primary" (the output that contains the virtual-desktop origin) or a decimal index
	// in DXGI enumeration order (adapter 0 first)
	Output string
	// FollowInputDesktop makes y2-wincap attach its capture thread to the input desktop (the secure helper, which
	// captures the Winlogon desktop)
	FollowInputDesktop bool
}

// Validate checks the ranges (y2-wincap checks them again).
func (p Params) Validate() error {
	if p.FPS < 1 || p.FPS > 60 {
		return fmt.Errorf("fps must be 1..60 (%d)", p.FPS)
	}
	if p.BitrateKbps < 100 || p.BitrateKbps > 50000 {
		return fmt.Errorf("bitrate must be 100..50000 kbps (%d)", p.BitrateKbps)
	}
	if p.MaxWidth != 0 && (p.MaxWidth < 320 || p.MaxWidth > 7680) {
		return fmt.Errorf("max width must be 0 or 320..7680 (%d)", p.MaxWidth)
	}
	if p.Output != "primary" {
		n, err := strconv.Atoi(p.Output)
		if err != nil || n < 0 || n > 15 || strconv.Itoa(n) != p.Output {
			return fmt.Errorf("output must be primary or 0..15 (%q)", p.Output)
		}
	}
	return nil
}

// Args builds the y2-wincap command line. metaHandle is the inherited handle of the metadata pipe (cursor and monitor
// messages, internal/cursor). --idr-ms bounds the keyframe interval (1 second, as on Linux).
func Args(p Params, metaHandle uintptr) []string {
	a := []string{
		"--framed",
		"--meta-handle", strconv.FormatUint(uint64(metaHandle), 10),
		"--fps", strconv.Itoa(p.FPS),
		"--bitrate", strconv.Itoa(p.BitrateKbps),
		"--max-width", strconv.Itoa(p.MaxWidth),
		"--output", p.Output,
		"--idr-ms", "1000",
	}
	if p.FollowInputDesktop {
		a = append(a, "--follow-input-desktop")
	}
	return a
}

// Commands on y2-wincap's standard input (one per line; y2-wincap rejects anything else and exits on end of input).
const (
	CmdKeyframe = "keyframe" // make the next frame an IDR
	CmdResend   = "resend"   // send FORMAT, MONITOR, the current shape and state again
	CmdRefresh  = "refresh"  // re-create the duplication: the next frame is the whole current screen
	CmdStop     = "stop"     // stop capturing and exit
)

func validCommand(c string) bool {
	return c == CmdKeyframe || c == CmdResend || c == CmdRefresh || c == CmdStop
}

// Process is a running y2-wincap. The real one is started by StartWincap (Windows); tests use fakes.
type Process interface {
	Stdout() io.Reader                // framed access units
	Meta() io.Reader                  // metadata messages
	Stdin() io.Writer                 // commands
	Kill()                            // terminate at once
	Wait() (stderr string, err error) // wait for exit; stderr is the bounded tail of its standard error
}

// Starter starts y2-wincap. It creates a new metadata pipe for each process (the parent closes its copy of the write
// end after the start, so the reader sees the end when the child exits) and builds the command line with args, given
// the handle value the child inherits.
type Starter func(ctx context.Context, args func(metaHandle uintptr) []string) (Process, error)

// ErrCaptureBroken means y2-wincap crashed repeatedly in a short time.
var ErrCaptureBroken = errors.New("y2-wincap keeps failing")

const (
	crashLimit  = 3
	crashWindow = time.Minute
)

// Encoder runs y2-wincap for one screen sharing period, restarting it when it exits.
type Encoder struct {
	Start    Starter
	Params   Params
	Log      *slog.Logger
	OnCursor func(cursor.Event) // called from the metadata reader goroutine
	// RestartDelay is the wait before restarting y2-wincap (DXGI_ERROR_ACCESS_LOST on a desktop switch makes it exit
	// with a distinct code and is restarted at once; 0 means 1 second)
	RestartDelay time.Duration
	// Blocked reports that the screen cannot be captured for now (user helper: the input desktop is the lock screen or
	// a UAC prompt, which only the secure helper can reach; DuplicateOutput then fails with access denied). When
	// y2-wincap fails while Blocked is true, the failure is not counted towards ErrCaptureBroken: Run waits until
	// Blocked is false and starts y2-wincap again, so the connection and the client's last picture stay. nil: never
	Blocked func() bool
	// BlockedPoll is how often Blocked is checked while waiting (0 means 250 ms)
	BlockedPoll time.Duration

	mu  sync.Mutex
	ctl io.Writer
}

// Command sends a command to the running y2-wincap (ignored if none is running).
func (e *Encoder) Command(c string) error {
	if !validCommand(c) {
		return fmt.Errorf("unknown y2-wincap command %q", c)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctl == nil {
		return nil
	}
	_, err := io.WriteString(e.ctl, c+"\n")
	return err
}

// RequestKeyframe asks for an IDR frame (the client's keyframe request).
func (e *Encoder) RequestKeyframe() { _ = e.Command(CmdKeyframe) }

// ResendCursor asks y2-wincap to send the cursor information again.
func (e *Encoder) ResendCursor() { _ = e.Command(CmdResend) }

// Refresh asks y2-wincap to take the whole screen again (after the display was woken up).
func (e *Encoder) Refresh() { _ = e.Command(CmdRefresh) }

// Run runs y2-wincap until ctx ends. out receives the frames; an error from out ends Run with that error (wrapped in
// OutError). If y2-wincap fails crashLimit times within crashWindow, Run returns ErrCaptureBroken.
func (e *Encoder) Run(ctx context.Context, out func(Frame) error) error {
	if err := e.Params.Validate(); err != nil {
		return err
	}
	var crashes []time.Time
	for {
		n, err := e.runOnce(ctx, out)
		var oe *OutError
		if ctx.Err() != nil {
			return nil
		}
		if errors.As(err, &oe) {
			return err
		}
		if e.Blocked != nil && e.Blocked() {
			// not a failure of y2-wincap: wait for the user's desktop (at Debug: other users can read the event log, and
			// it tells when the screen was locked)
			e.Log.Debug("the screen cannot be captured while another desktop is in front; waiting for it to return",
				"frames", n)
			if !e.waitUnblocked(ctx) {
				return nil
			}
			crashes = crashes[:0]
			continue
		}
		now := time.Now()
		if n == 0 {
			crashes = append(crashes, now)
			for len(crashes) > 0 && now.Sub(crashes[0]) > crashWindow {
				crashes = crashes[1:]
			}
			if len(crashes) >= crashLimit {
				return fmt.Errorf("%w (%d times within %v; last: %v)", ErrCaptureBroken, len(crashes), crashWindow, err)
			}
		} else {
			crashes = crashes[:0]
		}
		e.Log.Warn("y2-wincap exited; restarting", "frames", n, "err", err)
		d := e.RestartDelay
		if d == 0 {
			d = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(d):
		}
	}
}

// waitUnblocked waits until Blocked reports false (true) or ctx ends (false).
func (e *Encoder) waitUnblocked(ctx context.Context) bool {
	poll := e.BlockedPoll
	if poll == 0 {
		poll = 250 * time.Millisecond
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	for e.Blocked() {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	return ctx.Err() == nil
}

func (e *Encoder) runOnce(ctx context.Context, out func(Frame) error) (int, error) {
	p, err := e.Start(ctx, func(h uintptr) []string { return Args(e.Params, h) })
	if err != nil {
		return 0, err
	}
	e.mu.Lock()
	e.ctl = p.Stdin()
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.ctl = nil
		e.mu.Unlock()
	}()
	metaDone := make(chan struct{})
	go func() {
		defer close(metaDone)
		e.readMeta(p.Meta())
	}()
	start := time.Now()
	n, perr := Pump(p.Stdout(), func() uint64 { return uint64(time.Since(start).Microseconds()) }, out)
	if errors.Is(perr, ErrFramed) {
		e.Log.Warn("y2-wincap output is corrupt; stopping it", "err", perr)
	}
	p.Kill()
	stderr, werr := p.Wait()
	<-metaDone
	var oe *OutError
	if errors.As(perr, &oe) {
		return n, perr
	}
	if stderr != "" {
		return n, fmt.Errorf("%v: %s", werr, stderr)
	}
	if werr == nil {
		werr = perr
	}
	return n, werr
}

// readMeta reads metadata messages and passes them to OnCursor. After an invalid message the rest is discarded (the
// message boundaries are lost) but still read, so y2-wincap never blocks on writing.
func (e *Encoder) readMeta(r io.Reader) {
	for {
		ev, err := cursor.Read(r)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				e.Log.Warn("cannot read metadata from y2-wincap; discarding it from now on", "err", err)
				_, _ = io.Copy(io.Discard, r)
			}
			return
		}
		if e.OnCursor != nil {
			e.OnCursor(ev)
		}
	}
}
