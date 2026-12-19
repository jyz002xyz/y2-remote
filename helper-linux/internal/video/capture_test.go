package video

import (
	"context"
	"errors"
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

// y2-capture の引数：先頭の指定（--framed、キーフレームの間隔の上限）と、「--」の後ろが、gst-launch-1.0 の経路の
// パイプラインの残りから videorate と framerate の指定を除き、fdsink を appsink name=y2out にしたものであること（案 R）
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
			t.Fatalf("%s: 先頭 %q", c.elem, a)
		}
		gst := Pipeline(c.elem, c.conv, st, p)
		j := slices.Index(gst, "sync=true") // pipewiresrc … ! identity sync=true ! の後ろ
		if j < 0 {
			t.Fatalf("%q", gst)
		}
		// gst-launch の経路から videorate・framerate・fdsink を除いたもの
		var want []string
		g := gst[j+2:]
		for k := 0; k < len(g); k++ {
			switch {
			case g[k] == "videorate":
				k++ // 続く "!"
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
			t.Errorf("%s/%s: パイプラインの残り:\n%q\n%q", c.elem, c.conv, a[i+1:], want)
		}
		rest := strings.Join(a[i+1:], " ")
		if strings.Contains(rest, "videorate") || strings.Contains(rest, "framerate") || strings.Contains(rest, "pipewiresrc") ||
			strings.Contains(rest, "identity") || !strings.HasSuffix(rest, "alignment=au ! appsink name=y2out") {
			t.Errorf("%s: %s", c.elem, rest)
		}
		if !strings.Contains(strings.Join(gst, " "), "videorate") {
			t.Errorf("%s: pipewiresrc の経路には videorate を残す", c.elem)
		}
	}
}

// framedAUs は、--framed の AU（AUD＋IDR のスライス）を n 個書いたファイルを作り、そのパスを返す（偽の y2-capture が cat する）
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

// 偽の y2-capture を作る（シェルスクリプト）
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

// 最初のフレームを出す前に終わったら、使えない（ErrCaptureBroken）
func TestRunCaptureBrokenAtStart(t *testing.T) {
	e := testEncoder(fakeCapture(t, "echo 起動できません >&2; exit 1\n"))
	st := backend.Stream{Node: 1, Width: 640, Height: 480, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := e.Run(ctx, st, func(Info) {}, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) {
		t.Fatalf("%v", err)
	}
	// パスがないときも同じ
	if err := testEncoder("").Run(ctx, st, func(Info) {}, func(Frame) error { return nil }); !errors.Is(err, ErrCaptureBroken) {
		t.Fatalf("パスなし: %v", err)
	}
}

// フレームを出してから落ちるのを繰り返したら、3 回目で使えない。カーソルのメッセージと resend の指示も通る
func TestRunCaptureCrashes(t *testing.T) {
	// AU（AUD＋IDR のスライス）を 3 個出し、resend の指示を受けたら FORMAT（1280x720）を fd 3 に書いて、異常終了する
	script := `cat ` + framedAUs(t, 3) + `
printf '\x01\x00\x00\x00\x08\x00\x00\x00\x00\x05\x00\x00\xd0\x02\x00\x00' >&3
if read -r -t 3 line && [ "$line" = resend ]; then
  printf '\x01\x00\x00\x00\x08\x00\x00\x00\x00\x05\x00\x00\xd0\x02\x00\x00' >&3
fi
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
	if !errors.Is(err, ErrCaptureBroken) || !strings.Contains(err.Error(), "3 回") {
		t.Fatalf("%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if frames < 3 || formats != 6 {
		t.Fatalf("frames=%d formats=%d（各回 2：起動時と resend）", frames, formats)
	}
}

// y2-capture 自身の失敗では VA-API を疑わない（使えないのは y2-capture）。GStreamer の要素のエラーなら VA-API を疑う
func TestRunCaptureFailureDoesNotBlameVA(t *testing.T) {
	st := backend.Stream{Node: 1, Width: 1280, Height: 720, CursorMetadata: true}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	e := testEncoderChoice(fakeCapture(t, "echo 'y2-capture: PipeWire に接続できません' >&2; exit 1\n"), Auto)
	var encs []string
	err := e.Run(ctx, st, func(i Info) { encs = append(encs, i.Encoder) }, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) || e.vaBroke || len(encs) != 1 || !strings.HasPrefix(encs[0], "va") {
		t.Fatalf("err=%v vaBroke=%v encs=%v", err, e.vaBroke, encs)
	}
	e = testEncoderChoice(fakeCapture(t, "echo 'y2-capture: GStreamer のエラー（vah264lpenc0）: 失敗' >&2; exit 1\n"), Auto)
	encs = nil
	err = e.Run(ctx, st, func(i Info) { encs = append(encs, i.Encoder) }, func(Frame) error { return nil })
	if !errors.Is(err, ErrCaptureBroken) || !e.vaBroke || len(encs) != 2 || encs[1] != "x264enc" {
		t.Fatalf("err=%v vaBroke=%v encs=%v", err, e.vaBroke, encs)
	}
}

// SetEmbed：動いている y2-capture に embed の指示を送り、起動し直したときは --embed で引き継ぐ
func TestRunCaptureEmbed(t *testing.T) {
	logf := filepath.Join(t.TempDir(), "log")
	// 起動の引数を記録し、AU を 2 個出し、標準入力の指示を記録する。
	// embed 1 を受けたら異常終了する（起動し直させる）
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
		t.Fatal("最初のフレームが届きません")
	}
	e.SetEmbed(true)
	e.SetEmbed(true) // 同じ値はくり返さない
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
		t.Fatalf("記録:\n%s", log)
	}
	if strings.Count(log, "cmd embed 1") != 1 {
		t.Fatalf("同じ指示をくり返しました:\n%s", log)
	}
	if !e.Embed() {
		t.Fatal("Embed() が false")
	}
}
