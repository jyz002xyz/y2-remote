package video

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-windows/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-windows/internal/h264"
)

var (
	idrAU = []byte{0, 0, 0, 1, 0x67, 0x42, 0, 0, 0, 1, 0x68, 0xce, 0, 0, 1, 0x65, 0x88, 0x84}
	pAU   = []byte{0, 0, 1, 0x41, 0x9a, 0x02}
)

func framed(au []byte, pts uint64) []byte {
	b := append([]byte("Y2AU"), binary.BigEndian.AppendUint32(nil, uint32(len(au)))...)
	b = binary.BigEndian.AppendUint64(b, pts)
	return append(b, au...)
}

func TestPump(t *testing.T) {
	var in bytes.Buffer
	in.Write(framed(idrAU, 1000))
	in.Write(framed(pAU, framedPTSNone))
	in.Write(framed(pAU, 500)) // goes backwards
	var got []Frame
	n, err := Pump(&in, func() uint64 { return 7000 }, func(f Frame) error { got = append(got, f); return nil })
	if n != 3 || err != io.EOF {
		t.Fatalf("Pump = %d, %v", n, err)
	}
	if !got[0].Keyframe || got[1].Keyframe || got[0].PTSMicro != 1000 || got[1].PTSMicro != 7000 || got[2].PTSMicro != 7001 {
		t.Fatalf("frames %+v", got)
	}
}

func TestPumpRejects(t *testing.T) {
	long := append([]byte("Y2AU"), binary.BigEndian.AppendUint32(nil, h264.MaxAU+1)...)
	long = append(long, make([]byte, 8)...)
	for name, b := range map[string][]byte{
		"magic":       append([]byte("XXXX"), framed(pAU, 0)[4:]...),
		"zero length": framed(nil, 0),
		"too long":    long,
		"not annex-b": framed([]byte{1, 2, 3, 4}, 0),
		"truncated":   framed(idrAU, 0)[:20],
	} {
		_, err := Pump(bytes.NewReader(b), func() uint64 { return 0 }, func(Frame) error { return nil })
		if !errors.Is(err, ErrFramed) && !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a consumer error is reported as OutError
	_, err := Pump(bytes.NewReader(framed(pAU, 0)), func() uint64 { return 0 }, func(Frame) error { return io.ErrClosedPipe })
	var oe *OutError
	if !errors.As(err, &oe) || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("consumer error: %v", err)
	}
}

func FuzzPump(f *testing.F) {
	f.Add(framed(idrAU, 1))
	f.Add(append(framed(pAU, 2), framed(idrAU, 3)...))
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _ = Pump(bytes.NewReader(b), func() uint64 { return 0 }, func(fr Frame) error {
			if err := h264.Check(fr.Data); err != nil {
				t.Fatalf("an invalid access unit was passed on: %v", err)
			}
			return nil
		})
	})
}

func TestParams(t *testing.T) {
	ok := Params{FPS: 30, BitrateKbps: 4000, Output: "primary"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	a := strings.Join(Args(ok, 1234), " ")
	if a != "--framed --meta-handle 1234 --fps 30 --bitrate 4000 --max-width 0 --output primary --idr-ms 1000" {
		t.Fatalf("args %q", a)
	}
	secure := Params{FPS: 15, BitrateKbps: 2000, MaxWidth: 1280, Output: "2", FollowInputDesktop: true}
	if err := secure.Validate(); err != nil {
		t.Fatal(err)
	}
	a = strings.Join(Args(secure, 8), " ")
	if a != "--framed --meta-handle 8 --fps 15 --bitrate 2000 --max-width 1280 --output 2 --idr-ms 1000 --follow-input-desktop" {
		t.Fatalf("args %q", a)
	}
	for _, bad := range []Params{
		{FPS: 0, BitrateKbps: 4000, Output: "primary"},
		{FPS: 30, BitrateKbps: 1, Output: "primary"},
		{FPS: 30, BitrateKbps: 4000, MaxWidth: 100, Output: "primary"},
		{FPS: 30, BitrateKbps: 4000, Output: "01"},
		{FPS: 30, BitrateKbps: 4000, Output: "16"},
		{FPS: 30, BitrateKbps: 4000, Output: "--evil"},
	} {
		if bad.Validate() == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

// TestOutputSize uses the same cases as TestOutputSize in capture-win/tests/test_protocol.cpp.
func TestOutputSize(t *testing.T) {
	for _, c := range []struct{ w, h, max, ow, oh int }{
		{1920, 1080, 0, 1920, 1080},
		{1921, 1081, 0, 1920, 1080},
		{2560, 1440, 1280, 1280, 720},
		{1366, 768, 1280, 1280, 720},
		{1280, 720, 1920, 1280, 720},
		{1, 720, 0, 0, 0},
	} {
		if ow, oh := OutputSize(c.w, c.h, c.max); ow != c.ow || oh != c.oh {
			t.Errorf("OutputSize(%d, %d, %d) = %d, %d; want %d, %d", c.w, c.h, c.max, ow, oh, c.ow, c.oh)
		}
	}
}

// fakeProc is a y2-wincap stand-in that writes the given output and records its commands.
type fakeProc struct {
	out, meta io.Reader
	mu        sync.Mutex
	cmds      bytes.Buffer
	killed    chan struct{}
	once      sync.Once
}

func (p *fakeProc) Stdout() io.Reader { return p.out }
func (p *fakeProc) Meta() io.Reader   { return p.meta }
func (p *fakeProc) Stdin() io.Writer  { return writerFunc(p.write) }
func (p *fakeProc) Kill()             { p.once.Do(func() { close(p.killed) }) }
func (p *fakeProc) Wait() (string, error) {
	<-p.killed
	return "", errors.New("exit status 1")
}
func (p *fakeProc) write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cmds.Write(b)
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(b []byte) (int, error) { return w(b) }

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestEncoderRunAndCommands(t *testing.T) {
	var meta bytes.Buffer
	meta.Write(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 1), 8))
	meta.Write(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, 640), 480))
	pr, pw := io.Pipe()
	fp := &fakeProc{out: pr, meta: &meta, killed: make(chan struct{})}
	var gotArgs []string
	var events []cursor.Event
	var evmu sync.Mutex
	e := &Encoder{
		Params: Params{FPS: 30, BitrateKbps: 4000, Output: "primary"},
		Log:    quietLog(),
		Start: func(ctx context.Context, args func(uintptr) []string) (Process, error) {
			gotArgs = args(42)
			return fp, nil
		},
		OnCursor: func(ev cursor.Event) { evmu.Lock(); events = append(events, ev); evmu.Unlock() },
	}
	if err := e.Command("rm -rf"); err == nil {
		t.Fatal("unknown command accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	frames := make(chan Frame, 4)
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, func(f Frame) error { frames <- f; return nil }) }()
	go pw.Write(framed(idrAU, 10))
	f := <-frames
	if !f.Keyframe {
		t.Fatal("first frame is not a keyframe")
	}
	e.RequestKeyframe()
	e.ResendCursor()
	cancel()
	pw.Close()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(strings.Join(gotArgs, " "), "--meta-handle 42") {
		t.Fatalf("args %v", gotArgs)
	}
	fp.mu.Lock()
	cmds := fp.cmds.String()
	fp.mu.Unlock()
	if cmds != "keyframe\nresend\n" {
		t.Fatalf("commands %q", cmds)
	}
	evmu.Lock()
	defer evmu.Unlock()
	if len(events) != 1 || events[0] != (cursor.Format{Width: 640, Height: 480}) {
		t.Fatalf("metadata events %+v", events)
	}
}

func TestEncoderGivesUpAfterRepeatedCrashes(t *testing.T) {
	starts := 0
	e := &Encoder{
		Params:       Params{FPS: 30, BitrateKbps: 4000, Output: "0"},
		Log:          quietLog(),
		RestartDelay: time.Millisecond,
		Start: func(ctx context.Context, args func(uintptr) []string) (Process, error) {
			starts++
			return &fakeProc{out: bytes.NewReader(nil), meta: bytes.NewReader(nil), killed: make(chan struct{})}, nil
		},
	}
	err := e.Run(context.Background(), func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) || starts != crashLimit {
		t.Fatalf("Run = %v after %d starts", err, starts)
	}
}

// Failures while another desktop is in front (lock screen, UAC prompt) are not counted: Run waits for the desktop and
// starts y2-wincap again, without giving up
func TestEncoderWaitsWhileBlocked(t *testing.T) {
	var blocked atomic.Bool
	blocked.Store(true)
	var starts atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := &Encoder{
		Params:       Params{FPS: 30, BitrateKbps: 4000, Output: "0"},
		Log:          quietLog(),
		RestartDelay: time.Millisecond,
		BlockedPoll:  5 * time.Millisecond,
		Blocked:      blocked.Load,
		Start: func(ctx context.Context, args func(uintptr) []string) (Process, error) {
			starts.Add(1)
			return &fakeProc{out: bytes.NewReader(nil), meta: bytes.NewReader(nil), killed: make(chan struct{})}, nil
		},
	}
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx, func(Frame) error { return nil }) }()
	time.Sleep(100 * time.Millisecond)
	if n := starts.Load(); n != 1 {
		t.Fatalf("%d starts while blocked (want 1: started, failed, then waiting)", n)
	}
	blocked.Store(false)
	// unblocked: started again; the failures now count and Run gives up after crashLimit
	select {
	case err := <-done:
		if !errors.Is(err, ErrCaptureBroken) || starts.Load() != 1+crashLimit {
			t.Fatalf("Run = %v after %d starts", err, starts.Load())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not end")
	}
	// ctx ends while waiting: Run returns nil
	blocked.Store(true)
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel2() }()
	if err := e.Run(ctx2, func(Frame) error { return nil }); err != nil {
		t.Fatalf("Run after cancel while blocked = %v", err)
	}
}

func TestEncoderStopsOnConsumerError(t *testing.T) {
	e := &Encoder{
		Params: Params{FPS: 30, BitrateKbps: 4000, Output: "primary"},
		Log:    quietLog(),
		Start: func(ctx context.Context, args func(uintptr) []string) (Process, error) {
			return &fakeProc{out: bytes.NewReader(framed(pAU, 1)), meta: bytes.NewReader(nil), killed: make(chan struct{})}, nil
		},
	}
	err := e.Run(context.Background(), func(Frame) error { return io.ErrClosedPipe })
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("Run = %v", err)
	}
}
