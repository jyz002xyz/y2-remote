package video

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
)

func TestOutputSize(t *testing.T) {
	cases := []struct {
		w, h, max, ww, wh int
	}{
		{1536, 960, 0, 1536, 960},
		{1537, 961, 0, 1536, 960},
		{3072, 1920, 1536, 1536, 960},
		{1920, 1080, 1280, 1280, 720},
		{1366, 768, 1280, 1280, 718}, // 719.6 → 719 → 偶数に切り下げ
		{800, 600, 1280, 800, 600},
	}
	for _, c := range cases {
		w, h := OutputSize(c.w, c.h, Params{MaxWidth: c.max})
		if w != c.ww || h != c.wh {
			t.Errorf("%dx%d max=%d: got %dx%d want %dx%d", c.w, c.h, c.max, w, h, c.ww, c.wh)
		}
	}
}

func TestPipelineX264(t *testing.T) {
	st := backend.Stream{Node: 99, Width: 1536, Height: 960}
	a := strings.Join(Pipeline("x264enc", "", st, Params{FPS: 30, BitrateKbps: 4000}), " ")
	for _, want := range []string{
		"pipewiresrc path=99 do-timestamp=true keepalive-time=100 ! identity sync=true !",
		"video/x-raw,format=I420,width=1536,height=960,framerate=30/1",
		"x264enc tune=zerolatency speed-preset=ultrafast key-int-max=30 bitrate=4000",
		"video/x-h264,profile=constrained-baseline",
		"h264parse config-interval=-1",
		"video/x-h264,stream-format=byte-stream,alignment=au ! fdsink fd=1 sync=false",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("%q が含まれない:\n%s", want, a)
		}
	}
	if strings.Contains(a, "fd=3") {
		t.Error("Remote がないのに fd=3 がある")
	}
}

func TestPipelineVAAndRemote(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st := backend.Stream{Node: 7, Width: 3072, Height: 1920, Remote: f}
	a := strings.Join(Pipeline("vah264lpenc", ConvCPU, st, Params{FPS: 20, MaxWidth: 1920}), " ")
	for _, want := range []string{
		"pipewiresrc fd=3 path=7 do-timestamp=true keepalive-time=100 ! identity sync=true ! videoconvert ! videoscale",
		"videoconvert ! videoscale ! videorate ! video/x-raw,format=NV12,width=1920,height=1200,framerate=20/1 ! vah264lpenc",
		"vah264lpenc key-int-max=20 b-frames=0 ref-frames=1",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("%q が含まれない:\n%s", want, a)
		}
	}
	if strings.Contains(a, "bitrate=") {
		t.Error("VA-API（CQP）に bitrate を渡している")
	}
}

// vapostproc の経路：BGRx のまま vapostproc で縮小と NV12 への変換を行い、その後で fps をそろえる
func TestPipelineVAPostproc(t *testing.T) {
	st := backend.Stream{Node: 5, Width: 1280, Height: 720}
	a := strings.Join(Pipeline("vah264lpenc", ConvGPU, st, Params{FPS: 30}), " ")
	want := "pipewiresrc path=5 do-timestamp=true keepalive-time=100 ! identity sync=true ! videoconvert ! video/x-raw,format=BGRx ! vapostproc ! " +
		"video/x-raw(memory:VAMemory),format=NV12,width=1280,height=720 ! videorate ! video/x-raw(memory:VAMemory),framerate=30/1 ! " +
		"vah264lpenc key-int-max=30 b-frames=0 ref-frames=1 ! video/x-h264,profile=constrained-baseline"
	if !strings.Contains(a, want) {
		t.Errorf("想定と違う:\n%s\n期待:\n%s", a, want)
	}
}

// 色の変換の経路の選び方（2026-12-15 の実機の計測。高さ・幅を 16 と 32 の倍数に切り上げた値が同じか）
func TestVAConvert(t *testing.T) {
	cases := []struct {
		w, h     int
		postproc bool
		want     string
	}{
		{1280, 720, true, ConvGPU}, // 720 → 720 / 736：videoconvert の経路では色が 32 行下にずれる
		{1280, 720, false, ""},
		{1280, 712, true, ConvGPU},
		{1536, 960, true, ConvGPU}, // どちらも安全なら vapostproc（CPU が小さく、色も正確）
		{1536, 960, false, ConvCPU},
		{1920, 1080, true, ConvGPU},
		{1440, 900, true, ConvGPU}, // 912 / 928、幅 1440 は 32 の倍数
		{1360, 768, true, ConvCPU}, // 幅 1360 → 1360 / 1376：vapostproc の経路では行がずれる。高さ 768 は安全
		{1680, 1050, true, ConvCPU},
		{1360, 720, true, ""}, // 幅も高さも当たる
		{1200, 720, true, ""},
		{1366, 768, true, ConvGPU},  // 1376 / 1376
		{1024, 600, false, ConvCPU}, // 608 / 608
	}
	for _, c := range cases {
		if got := VAConvert(c.w, c.h, c.postproc); got != c.want {
			t.Errorf("%dx%d postproc=%v: %q（期待 %q）", c.w, c.h, c.postproc, got, c.want)
		}
	}
}

func TestPick(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	has := func(set ...string) func(string) bool {
		return func(e string) bool {
			for _, s := range set {
				if s == e {
					return true
				}
			}
			return false
		}
	}
	cases := []struct {
		choice string
		have   []string
		broke  bool
		want   string // 空ならエラー
	}{
		{Auto, []string{"vah264lpenc", "vapostproc", "x264enc"}, false, "vah264lpenc"},
		{Auto, []string{"vah264lpenc", "x264enc"}, false, "x264enc"}, // 1280x720 で vapostproc がない：VA-API では色がずれる
		{VA, []string{"vah264lpenc", "x264enc"}, false, ""},          // 明示しても、色がずれる大きさならエラー
		{Auto, []string{"vah264enc", "vah264lpenc", "vapostproc", "x264enc"}, false, "vah264enc"},
		{Auto, []string{"vah264lpenc", "x264enc"}, true, "x264enc"}, // VA-API が失敗した後
		{Auto, []string{"x264enc"}, false, "x264enc"},
		{Auto, nil, false, ""},
		{VA, []string{"x264enc"}, false, ""},
		{VA, []string{"vah264lpenc", "vapostproc"}, true, "vah264lpenc"}, // 明示したら失敗の後も使う
		{X264, []string{"vah264lpenc", "x264enc"}, false, "x264enc"},
		{X264, []string{"vah264lpenc"}, false, ""},
	}
	for i, c := range cases {
		e := &Encoder{Choice: c.choice, Has: has(c.have...), Log: log, vaBroke: c.broke}
		got, conv, err := e.Pick(1280, 720)
		if c.want == "" {
			if err == nil {
				t.Errorf("%d: エラーになるはず（%q）", i, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("%d: got %q, %v want %q", i, got, err, c.want)
		}
		if strings.HasPrefix(got, "va") != (conv != "") {
			t.Errorf("%d: %q の変換の経路が %q", i, got, conv)
		}
	}
}

// pipewiresrc の直後の identity sync=true（エンコーダにライブと判断させる）が、画面の取得の方式（仮想モニタ＝fd なし、
// 物理モニタ＝ポータルの fd）と、変換の経路（vapostproc、CPU での変換、x264enc）のすべてに入ること
func TestPipelineIdentitySyncAllPaths(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, remote := range []*os.File{nil, f} {
		for _, c := range []struct{ elem, conv string }{{"vah264lpenc", ConvGPU}, {"vah264lpenc", ConvCPU}, {"x264enc", ""}} {
			st := backend.Stream{Node: 9, Width: 1280, Height: 720, Remote: remote}
			a := strings.Join(Pipeline(c.elem, c.conv, st, Params{FPS: 30, BitrateKbps: 4000}), " ")
			if !strings.Contains(a, "keepalive-time=100 ! identity sync=true ! videoconvert") {
				t.Errorf("%s %s remote=%v: pipewiresrc の直後に identity sync=true がない:\n%s", c.elem, c.conv, remote != nil, a)
			}
			if strings.Count(a, "identity") != 1 {
				t.Errorf("%s %s: identity が 1 つでない:\n%s", c.elem, c.conv, a)
			}
		}
	}
}
