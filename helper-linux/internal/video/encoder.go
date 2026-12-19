// Package video は、PipeWire のストリームを GStreamer の子プロセス（gst-launch-1.0）で H.264 にし、
// アクセスユニットごとに渡す。
//
// エンコーダは自動選択：VA-API（vah264enc、なければ vah264lpenc）が使えれば使い、使えなければ x264enc。
// VA-API のパイプラインが最初のフレームを出す前に失敗したら、以後は x264enc に切り替える（ヘッドレスのセッションなど、
// GPU を使えない環境のため）。
//
// キーフレーム要求への対応：GOP を fps と同じ（1 秒）にして、どの時点から見ても 1 秒以内に IDR が来るようにする。
// パイプラインの再起動は、PipeWire への接続のやり直しを伴い遅く（数百 ms〜）、映像が途切れるので使わない。
// IDR には h264parse（config-interval=-1）が SPS/PPS を付ける。
//
// VA-API の色の変換の経路（2026-12-15 の調査。docs/ARCHITECTURE.md）：この環境（GStreamer 1.28.2 の va、iHD 26.1.2、Ice Lake）では、
// システムメモリの画像を VA の面に写してエンコーダに渡すと、大きさによって色や行がずれる。
//   - videoconvert で NV12 にして渡す経路：高さを 16 の倍数に切り上げた値と 32 の倍数に切り上げた値が違う
//     （720、712、900、1200 など）と、色の面（UV）が 32 行など下にずれる（色だけが下にずれた二重の映像になる）
//   - BGRx のまま VA の面に写し、vapostproc（GPU）で NV12 にする経路：幅について同じ条件（1360、1680、1200 など）で行がずれる
//
// そこで、幅が条件に当たらなければ後者（vapostproc。CPU の負荷が小さく、色も正確）、幅が当たり高さが当たらなければ前者を使い、
// どちらも当たるなら VA-API を使わない（x264enc）。1280×768 での計測：CPU は vapostproc が 1 コアの約 16%、videoconvert が約 24%
// （30 fps で毎フレーム変換したとき）。色が大きく違う画素は vapostproc 0.0%、videoconvert 2.3%
//
// エンコーダの出力の待ち（2026-12-15 の調査。docs/ARCHITECTURE.md）：VA-API のエンコーダは、入力の形式が決まったときに一度だけ
// 上流に latency を問い合わせ、ライブでなければ出力を 4 フレームまで待たせる（新しいフレームは次の入力が来るまで出ない。
// 静止中は送り直しの 100ms ごと）。pipewiresrc はストリームが始まるまで「ライブでない」と答え、問い合わせはその前に来る。
// そこで pipewiresrc の直後に identity sync=true を置く（sync=true の identity は、問い合わせに常にライブと答える）。
// x264enc（tune=zerolatency）はこの判断をしないが、同じパイプラインにしておく
//
// y2-capture（2026-12-15。docs/ARCHITECTURE.md）：ストリームがカーソルをメタデータで渡すとき（Stream.CursorMetadata）は、
// gst-launch-1.0 と pipewiresrc の代わりに y2-capture（capture/。C のプログラム）を起動する。y2-capture は PipeWire を
// 読み、画素を appsrc（ライブ、取得の時刻、100ms ごとの送り直し）で、ここで組み立てたパイプラインの残り（変換・エンコード）に
// 渡し、カーソルの形と位置を fd 3 に書く（internal/cursor）。y2-capture が使えないとき（最初のフレームを出す前に終わる、
// 短い間に何度も落ちる）は ErrCaptureBroken を返し、呼び出し側は映像に描き込む方式（cursor-mode=embedded と gst-launch-1.0）に戻す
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

// エンコーダの種類（-encoder の値）
const (
	Auto = "auto"
	VA   = "va"
	X264 = "x264"
)

// Params は映像のパラメータ。
type Params struct {
	FPS         int // 出力の fps（pipewiresrc の経路は videorate で固定する。y2-capture の経路は y2-capture が 1 フレームごとに送り直してそろえる）
	BitrateKbps int // x264enc の目標ビットレート（vah264lpenc は CQP のみのため使わない）
	MaxWidth    int // 0 より大きければ、これを超える幅は縮小する（縦横比は保つ）
}

// OutputSize はストリームの大きさから、エンコードする大きさ（偶数）を求める。
func OutputSize(w, h int, p Params) (int, int) {
	if p.MaxWidth > 0 && w > p.MaxWidth {
		h = h * p.MaxWidth / w
		w = p.MaxWidth
	}
	return w &^ 1, h &^ 1
}

// VA-API のときの色の変換の経路
const (
	ConvCPU = "videoconvert" // videoconvert（CPU）で NV12 にして渡す
	ConvGPU = "vapostproc"   // BGRx のまま VA の面に写し、vapostproc（GPU）で NV12 にする
)

// aligned16Is32 は、n を 16 の倍数に切り上げた値と、32 の倍数に切り上げた値が同じかを返す。
func aligned16Is32(n int) bool { return (n+15)&^15 == (n+31)&^31 }

// VAConvert は、出力の大きさから、VA-API のエンコーダへの色の変換の経路を決める（パッケージの説明を参照）。
// 安全な経路がなければ空を返す（このときは VA-API を使わない）。
func VAConvert(w, h int, hasPostproc bool) string {
	switch {
	case hasPostproc && aligned16Is32(w):
		return ConvGPU
	case aligned16Is32(h):
		return ConvCPU
	}
	return ""
}

// Pipeline は gst-launch-1.0 の引数を組み立てる。elem はエンコーダの要素名（x264enc、vah264lpenc など）、
// conv は VA-API のときの色の変換の経路（ConvCPU / ConvGPU。x264enc では使わない）。
func Pipeline(elem, conv string, st backend.Stream, p Params) []string {
	w, h := OutputSize(st.Width, st.Height, p)
	src := []string{"pipewiresrc"}
	if st.Remote != nil {
		src = append(src, "fd=3") // ExtraFiles の 1 個目
	}
	// keepalive-time：画面に変化がないとフレームが来ないので、最後のフレームを 100ms ごとに送り直させる
	src = append(src, fmt.Sprintf("path=%d", st.Node), "do-timestamp=true", "keepalive-time=100")
	// identity sync=true：下流（エンコーダ）の latency の問い合わせに、常にライブと答えさせる（パッケージの説明を参照）。
	// フレームの時刻は取得の時刻（do-timestamp）で、すでに過ぎているので、時刻合わせの待ちは起きない
	src = append(src, "!", "identity", "sync=true")
	return PipelineFrom(src, elem, conv, w, h, p)
}

// PipelineFrom は、映像の元（src。gst-launch-1.0 の要素と引数）から先の引数を組み立てる
// （色のずれの試験では、pipewiresrc の代わりに videotestsrc を使う）。
func PipelineFrom(src []string, elem, conv string, w, h int, p Params) []string {
	args := []string{"-q", "-e"}
	args = append(args, src...)
	args = append(args, "!")
	return append(args, Downstream(elem, conv, w, h, p)...)
}

// CaptureArgs は y2-capture の引数を組み立てる。カーソルのメッセージは fd 3（ExtraFiles の 1 個目）、
// PipeWire への接続（ポータルの fd）があれば fd 4。
//
// 2026-12-16 案 R：パイプラインの残り（CaptureDownstream）に videorate を置かない。videorate は、次の入力が来るまで
// 最新のフレームを出さないので、画面が止まると最後の変化が次の送り直しまで遅れる。代わりに、変換とエンコードの間を
// appsink name=y2mid と appsrc name=y2enc で分け、y2-capture がその間で fps をそろえる（変換の済んだフレームはすぐに渡し、
// 1 フレームの間に次が来なければ、変換の済んだ最後のフレームを参照のまま渡し直す。変換はやり直さない）。
// 受け手（ブラウザ）は、フレームの間隔がそろっていないと表示を遅らせる（静止中を 10 fps にしたら、受信から表示まで
// 約 70 ms 延びた）ので、静止中も 30 fps にする。出力は --framed（長さと PTS の頭つき。readFramed）で受け、次の
// アクセスユニットを待たずに確定する。--idr-ms はキーフレームの間隔の上限（そろえていれば key-int-max と同じ 1 秒）。
func CaptureArgs(elem, conv string, st backend.Stream, p Params) []string {
	w, h := OutputSize(st.Width, st.Height, p)
	args := []string{"--node", strconv.FormatUint(uint64(st.Node), 10), "--cursor-fd", "3",
		"--fps", strconv.Itoa(p.FPS), "--keepalive-ms", "100", "--framed", "--idr-ms", "1000"}
	if st.Remote != nil {
		args = append(args, "--pw-fd", "4")
	}
	args = append(args, "--")
	return append(args, CaptureDownstream(elem, conv, w, h, p)...)
}

// CaptureDownstream は、y2-capture の経路のパイプラインの残り（変換・エンコード・appsink name=y2out）。
// videorate と framerate の指定を置かない（CaptureArgs の説明を参照）。
func CaptureDownstream(elem, conv string, w, h int, p Params) []string {
	return downstream(elem, conv, w, h, p, false)
}

// Downstream は、生の映像（画面の形式）を受けて H.264 を fd 1 に書くまでの要素の並び（変換・videorate・エンコード・fdsink）。
// pipewiresrc の経路（y2-capture が使えないとき）で使う。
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
		// Ice Lake の vah264lpenc はレート制御が CQP だけ。B フレームなし・参照 1 枚で低遅延にする
		enc = []string{elem, fmt.Sprintf("key-int-max=%d", p.FPS), "b-frames=0", "ref-frames=1"}
		if conv == ConvGPU {
			// BGRx（画面の形式。PipeWire が BGRx なら videoconvert は素通し）のまま VA の面に写し、縮小と NV12 への変換は
			// vapostproc で行う。fps をそろえる videorate はその後に置く（静止中の送り直しのフレームを 30 fps に増やしてから
			// 写すと、写しと変換が 3 倍になる。videorate は VA の面への参照を複製するだけ）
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
		// 変換とエンコードの間（y2-capture がつなぎ、fps をそろえる）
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

// Frame は 1 アクセスユニット。
type Frame struct {
	Data     []byte
	Keyframe bool
	PTSMicro uint64
}

// Info は使っているエンコーダと映像の大きさ（video_info で知らせる）。
type Info struct {
	Encoder       string
	Width, Height int
	FPS           int
}

// Encoder は gst-launch-1.0（カーソルをメタデータで渡すストリームなら y2-capture）を動かし続ける。
type Encoder struct {
	Gst     string // gst-launch-1.0 のパス
	Capture string // y2-capture のパス（Stream.CursorMetadata のときに使う）
	Choice  string // Auto / VA / X264
	Params  Params
	Log     *slog.Logger
	// Has は GStreamer の要素があるかを調べる（テストで差し替える）
	Has func(elem string) bool
	// OnCursor は y2-capture から届いたカーソルのメッセージ（internal/cursor）を受け取る。nil なら捨てる
	OnCursor func(cursor.Event)

	mu      sync.Mutex
	vaBroke bool   // VA-API が使えなかった
	lastPTS uint64 // 最後に送った PTS（マイクロ秒。再起動・経路の切り替えをまたいで増え続ける）
	havePTS bool
	ctl     io.Writer // 動いている y2-capture の標準入力（指示を送る）。なければ nil
	embed   bool      // y2-capture にカーソルを映像に重ねさせる（SetEmbed。起動し直しても引き継ぐ）
}

// SetEmbed は、y2-capture にカーソルを映像に重ねさせるか（helper の「映像に描き込む」方式）を切り替える。
// 動いていればすぐに指示を送り、起動し直すときは --embed で引き継ぐ（接続は切らない。段階 4）。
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

// Embed は SetEmbed で決めた値を返す。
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

// ErrCaptureBroken は、y2-capture が使えない（最初のフレームを出す前に終わる、短い間に何度も落ちる）こと。
// 呼び出し側は、映像に描き込む方式に戻す。
var ErrCaptureBroken = errors.New("y2-capture が使えません")

// captureCrashLimit・captureCrashWindow：この間にこの回数落ちたら、y2-capture は使えないとみなす
const (
	captureCrashLimit  = 3
	captureCrashWindow = time.Minute
)

// RequestKeyframe は、動いている y2-capture に、次のフレームをキーフレームにさせる（クライアントのキーフレームの要求）。
// pipewiresrc の経路では何もしない（GOP＝1 秒で IDR が届く）。
func (e *Encoder) RequestKeyframe() {
	e.Command("keyframe")
}

// ResendCursor は、動いている y2-capture に、今の形式・形・状態をもう一度送らせる（新しいクライアントの接続のとき）。
func (e *Encoder) ResendCursor() {
	e.Command("resend")
}

// Command は、動いている y2-capture に指示を 1 行送る（動いていなければ何もしない）。
func (e *Encoder) Command(line string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ctl != nil {
		_, _ = io.WriteString(e.ctl, line+"\n")
	}
}

// HasElement は gst-inspect-1.0 で要素の有無を調べる。
func HasElement(elem string) bool {
	return exec.Command("gst-inspect-1.0", "--exists", elem).Run() == nil
}

// Pick は、出力の大きさ（w×h）で使うエンコーダの要素名と、VA-API のときの色の変換の経路を決める。
// 使えるものがなければエラー。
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
			return "", "", errors.New("VA-API の H.264 エンコーダ（vah264enc / vah264lpenc）がありません")
		}
		if conv == "" {
			return "", "", fmt.Errorf("%dx%d では VA-API の映像の色や行がずれます（幅・高さを 16 と 32 の倍数に切り上げた値が違い、"+
				"vapostproc もないか幅も当たる）。-encoder auto か x264 を使ってください", w, h)
		}
		return va, conv, nil
	case X264:
		if !e.Has("x264enc") {
			return "", "", errors.New("x264enc がありません（gstreamer1.0-plugins-ugly）")
		}
		return "x264enc", "", nil
	default:
		if va != "" && !vaBroke && conv != "" {
			return va, conv, nil
		}
		if va != "" && !vaBroke {
			e.Log.Warn("この大きさでは VA-API の映像の色や行がずれるため、x264enc を使います", "size", fmt.Sprintf("%dx%d", w, h))
		}
		if e.Has("x264enc") {
			return "x264enc", "", nil
		}
		return "", "", errors.New("H.264 のエンコーダがありません（scripts/setup-helper-linux.sh を参照）")
	}
}

// Run は ctx が終わるか out がエラーを返すまで、エンコーダを動かし続ける（落ちたら 1 秒後に再起動する）。
// onInfo はエンコーダを起動するたびに呼ぶ。
func (e *Encoder) Run(ctx context.Context, st backend.Stream, onInfo func(Info), out func(Frame) error) error {
	if e.Has == nil {
		e.Has = HasElement
	}
	useCapture := st.CursorMetadata
	if useCapture && e.Capture == "" {
		return fmt.Errorf("%w（パスが指定されていません）", ErrCaptureBroken)
	}
	var crashes []time.Time
	for {
		w, h := OutputSize(st.Width, st.Height, e.Params)
		elem, conv, err := e.Pick(w, h)
		if err != nil {
			return err
		}
		onInfo(Info{Encoder: elem, Width: w, Height: h, FPS: e.Params.FPS})
		n, err := e.runOnce(ctx, elem, conv, st, out)
		if ctx.Err() != nil {
			return nil
		}
		var oe outError
		if errors.As(err, &oe) {
			return oe.error
		}
		// y2-capture の経路では、GStreamer の要素のエラー（y2-capture のログの「GStreamer のエラー」）のときだけ VA-API を疑う
		// （PipeWire や y2-capture 自身の失敗で、VA-API を使わなくしない）
		vaSuspect := !useCapture || strings.Contains(err.Error(), "GStreamer のエラー")
		if n == 0 && strings.HasPrefix(elem, "va") && e.Choice == Auto && vaSuspect {
			e.mu.Lock()
			e.vaBroke = true
			e.mu.Unlock()
			e.Log.Warn("VA-API のエンコーダが最初のフレームを出す前に終了しました。以後は x264enc を使います", "encoder", elem, "err", err)
			continue
		}
		if useCapture {
			if n == 0 {
				return fmt.Errorf("%w（最初のフレームを出す前に終了しました: %v）", ErrCaptureBroken, err)
			}
			now := time.Now()
			crashes = append(crashes, now)
			for len(crashes) > 0 && now.Sub(crashes[0]) > captureCrashWindow {
				crashes = crashes[1:]
			}
			if len(crashes) >= captureCrashLimit {
				return fmt.Errorf("%w（%v の間に %d 回終了しました。最後: %v）", ErrCaptureBroken, captureCrashWindow, len(crashes), err)
			}
		}
		e.Log.Warn("GStreamer が終了しました。1 秒後に再起動します", "encoder", elem, "frames", n, "capture", useCapture, "err", err)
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
		// 標準入力は y2-capture への指示の経路。閉じると y2-capture は終わる
		if stdin, err = cmd.StdinPipe(); err != nil {
			return 0, err
		}
	}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	if st.CursorMetadata {
		cmd.ExtraFiles[0].Close() // 書く側は子だけが持つ（子が終われば読む側が EOF になる）
		e.mu.Lock()
		e.ctl = stdin
		if e.embed != embedArg {
			// 起動の準備の間に切り替えられた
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
	e.Log.Info("エンコーダを起動しました", "encoder", elem, "convert", conv, "size", fmt.Sprintf("%dx%d", w, h), "fps", e.Params.FPS,
		"node", st.Node, "gop", e.Params.FPS, "capture", st.CursorMetadata)
	e.Log.Debug("パイプライン", "args", strings.Join(args, " "))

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
		// --framed：頭の長さで 1 アクセスユニットが確定する
		hdr := make([]byte, framedHeader)
		for outErr == nil {
			au, pts, rerr := readFramed(stdout, hdr)
			if rerr != nil {
				if errors.Is(rerr, ErrFramed) {
					e.Log.Warn("y2-capture の出力が壊れています", "err", rerr)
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
				break // 最後のアクセスユニットは不完全な可能性があるので捨てる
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

// readCursor は y2-capture のカーソルのメッセージを読み、OnCursor に渡す。不正なメッセージがあれば、以後は読み捨てる
// （区切りが分からなくなるため。y2-capture が書けずに止まらないよう、最後まで読む）。
func (e *Encoder) readCursor(r io.Reader) {
	for {
		ev, err := cursor.Read(r)
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, os.ErrClosed) {
				e.Log.Warn("y2-capture のカーソルの情報を読めません。以後は捨てます", "err", err)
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

// ptsMapper は、送るフレームの PTS（マイクロ秒）を決める（1 回の起動ごとに作る。e.mu を持って呼ぶ）。
//   - y2-capture の経路：取得の時刻（appsrc の do-timestamp。起動ごとに 0 から）に、前の起動の続きになるずれを足す
//   - pipewiresrc の経路（時刻なし）：1 フレームの間隔ずつ増やす（videorate で fps が一定）
//
// どちらでも、前に送った PTS より必ず大きくする（ゲートウェイは差を RTP の時刻の進みにする）。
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
