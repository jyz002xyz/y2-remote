package video

// 実機（GPU）での色のずれの試験。Y2_VA_COLORTEST=1 のときだけ動かす（scripts/colortest-helper-linux.sh）。
//
// helper と同じパイプライン（PipelineFrom。元だけ pipewiresrc の代わりに videotestsrc）で既知の模様（colors。
// 画素ごとに色が違う）をエンコードし、ffmpeg のソフトウェアの復号器で戻して、エンコード前の模様と画素ごとに比べる。
// 色の面や行がずれると、ほとんどの画素の色が大きく違う（2026-12-15 の計測では 75〜100%。ずれがなければ 0〜5%）。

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

// 色が大きく違う（どれかのチャネルの差が 40 を超える）画素の割合の上限
const colorBadLimit = 0.10

func TestVAColorHardware(t *testing.T) {
	if os.Getenv("Y2_VA_COLORTEST") != "1" {
		t.Skip("Y2_VA_COLORTEST=1 のときだけ動かす（実機の GPU と gst-launch-1.0・ffmpeg が必要）")
	}
	for _, tool := range []string{"gst-launch-1.0", "ffmpeg"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s がありません", tool)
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
			t.Fatalf("大きさの書き方が違います: %q", s)
		}
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			t.Fatal(err)
		}
		bad := colorCheck(t, dir, elem, conv, w, h)
		t.Logf("%dx%d: %s %s 色が大きく違う画素 %.1f%%", w, h, elem, orDash(conv), bad*100)
		if bad > colorBadLimit {
			t.Errorf("%dx%d（%s %s）: 色が大きく違う画素が %.1f%%（色の面や行がずれている）", w, h, elem, orDash(conv), bad*100)
		}
		// 比較のため、選ばなかった VA-API の経路も測る（失敗にはしない。ずれる経路がずれることを記録に残す）
		if strings.HasPrefix(elem, "va") {
			for _, other := range []string{ConvCPU, ConvGPU} {
				if other != conv {
					t.Logf("    参考：%s %s では %.1f%%", elem, other, colorCheck(t, dir, elem, other, w, h)*100)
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

// colorCheck は、w×h の模様をエンコードして戻し、色が大きく違う画素の割合を返す。
func colorCheck(t *testing.T, dir, elem, conv string, w, h int) float64 {
	t.Helper()
	// pipewiresrc の直後と同じく identity sync=true を通す（Pipeline と同じ並び）
	src := []string{"videotestsrc", "num-buffers=6", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d,framerate=30/1", w, h), "!", "identity", "sync=true"}
	args := PipelineFrom(src, elem, conv, w, h, Params{FPS: 30, BitrateKbps: 8000})
	var stream, stderr bytes.Buffer
	cmd := exec.Command("gst-launch-1.0", args...)
	cmd.Stdout, cmd.Stderr = &stream, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%dx%d %s %s のエンコードに失敗: %v %s", w, h, elem, conv, err, stderr.String())
	}
	h264 := filepath.Join(dir, "s.h264")
	if err := os.WriteFile(h264, stream.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	// 4 コマ目を BGRx（1 画素 4 バイト。行の詰め物がない）で取り出す
	dec, err := exec.Command("ffmpeg", "-v", "error", "-i", h264, "-vf", `select=eq(n\,3)`, "-frames:v", "1",
		"-f", "rawvideo", "-pix_fmt", "bgr0", "-").Output()
	if err != nil {
		t.Fatalf("%dx%d の復号に失敗: %v", w, h, err)
	}
	ref, err := exec.Command("gst-launch-1.0", "-q", "videotestsrc", "num-buffers=1", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d", w, h), "!", "fdsink", "fd=1").Output()
	if err != nil {
		t.Fatalf("%dx%d の基準の模様を作れません: %v", w, h, err)
	}
	if len(dec) != w*h*4 || len(ref) != w*h*4 {
		t.Fatalf("%dx%d: 大きさが合いません（復号 %d、基準 %d バイト）", w, h, len(dec), len(ref))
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

// TestCaptureColorHardware は、y2-capture の経路（PipeWire → y2-capture の appsrc → Downstream）でも色や行がずれないことを
// 確かめる。Y2_CAPTURE_COLORTEST に y2-capture のパスを入れたときだけ動かす（scripts/colortest-helper-linux.sh --capture）。
// 既知の模様を pipewiresink（提供側）で PipeWire に流し、y2-capture に読ませる（画面には触れない）。
func TestCaptureColorHardware(t *testing.T) {
	bin := os.Getenv("Y2_CAPTURE_COLORTEST")
	if bin == "" {
		t.Skip("Y2_CAPTURE_COLORTEST=<y2-capture のパス> のときだけ動かす（実機の GPU と PipeWire が必要）")
	}
	for _, tool := range []string{"gst-launch-1.0", "ffmpeg", "pw-dump"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s がありません", tool)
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
			t.Fatalf("大きさの書き方が違います: %q", s)
		}
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			t.Fatal(err)
		}
		bad := captureColorCheck(t, bin, dir, elem, conv, w, h)
		t.Logf("%dx%d（y2-capture）: %s %s 色が大きく違う画素 %.1f%%", w, h, elem, orDash(conv), bad*100)
		if bad > colorBadLimit {
			t.Errorf("%dx%d（y2-capture、%s %s）: 色が大きく違う画素が %.1f%%", w, h, elem, orDash(conv), bad*100)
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
		t.Fatalf("提供側のノード %s が見つかりません", name)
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
	cmd.ExtraFiles = []*os.File{devnull} // fd 3（カーソル）は捨てる
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%dx%d: y2-capture: %v %s", w, h, err, stderr.String())
	}
	// --framed の頭を外して、H.264 のバイト列にする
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
		t.Fatalf("%dx%d の復号に失敗: %v", w, h, err)
	}
	ref, err := exec.Command("gst-launch-1.0", "-q", "videotestsrc", "num-buffers=1", "pattern=colors", "!",
		fmt.Sprintf("video/x-raw,format=BGRx,width=%d,height=%d", w, h), "!", "fdsink", "fd=1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(dec) != w*h*4 || len(ref) != w*h*4 {
		t.Fatalf("%dx%d: 大きさが合いません（復号 %d、基準 %d バイト。%s）", w, h, len(dec), len(ref), stderr.String())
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

// pwNodeByName は pw-dump から node.name のノードの ID を探す（なければ 0）。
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
		t.Logf("pw-dump を読めません: %v", err)
		return 0
	}
	for _, o := range objs {
		if o.Type == "PipeWire:Interface:Node" && o.Info.Props["node.name"] == name {
			return o.ID
		}
	}
	return 0
}
