// helper-linux は Linux（GNOME の Wayland）用のヘルパー（IPC v1）。
//
// GNOME のセッションの中で動く部品として作り、どのセッション（普段のデスクトップ／ヘッドレス）で動くかには依存しない。
// 画面の取得は、物理モニタ（seat0 のデスクトップ。開発と試験用）か、仮想モニタ（フェーズ2b のヘッドレスセッション。
// 物理モニタがないので、画面共有の間だけ Mutter に仮想モニタを作らせる）。既定（-capture auto）は物理モニタの有無で決める。
// フェーズ2a では手動で起動する。SSH などデスクトップのセッションの外から起動しても、同じユーザーのセッションバス
// （DBUS_SESSION_BUS_ADDRESS、既定は /run/user/<UID>/bus）に接続して動く。
//
// HELLO で capture_on_demand を宣言し、ゲートウェイから capture_start を受けてから capture_stop（または切断）までの間
// （＝クライアントが接続している間）だけ、Mutter のセッションを作り、画面を H.264 で送り、入力を注入する。
// 画面共有の間は、GNOME の上部バーに表示が出る（docs/ARCHITECTURE.md）。
// 確定文字列は、IBus の入力エンジン（y2-remote-commit）として CommitText で渡す。エンジンを登録した IBus への接続は
// helper-linux が動いている間保ち、画面共有の間だけ IBus のグローバルエンジンを切り替え、終わったら元に戻す。
// クライアントの操作（CONTROL set_text_method）で、そのセッションの間だけクリップボード方式に切り替えられる。
// IBus が使えなければ、クリップボード方式だけを使う。
// 上部バーの停止ボタンなどでセッションが外から閉じられたら、利用者の意思を尊重して、再開せずに終了する（終了コード 3）。
//
// カーソル（-cursor。2026-12-15 の決定。docs/ARCHITECTURE.md）：auto（既定）では、y2-capture（capture/。helper-linux と同じ
// ディレクトリか -capture-bin）が使えれば、カーソルを映像に描き込まず（Mutter の cursor-mode=metadata）、y2-capture で
// 映像とカーソルの形・位置を読む。使えなければ、または途中で使えなくなったら（最初のフレームの前に終わる、短い間に何度も
// 落ちる）、映像に描き込む方式（cursor-mode=embedded と gst-launch-1.0）に戻す。途中で戻すときは、ゲートウェイとの接続を
// 閉じ、ゲートウェイの再接続（capture_start の送り直し）で、描き込む方式のセッションを作り直す
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/cursor"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// exitClosedByUser は、セッションが外から閉じられたときの終了コード。
const exitClosedByUser = 3

func main() {
	defSock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sock := flag.String("socket", defSock, "待ち受ける IPC ソケット")
	capture := flag.String("capture", mutter.CaptureAuto, "画面の取得の方式：auto（物理モニタがなければ＝ヘッドレスセッションなら仮想モニタ、あれば物理モニタ）/ monitor / virtual")
	monitor := flag.String("monitor", "", "物理モニタの取得で使う connector 名（例 eDP-1、HDMI-1）。空なら主モニタ")
	virtualSize := flag.String("virtual-size", defaultVirtualSize, "仮想モニタの大きさ（幅x高さ、拡大率 1）。リフレッシュレートは -fps")
	fps := flag.Int("fps", 30, "映像の fps（GOP も同じ値＝1 秒）")
	bitrate := flag.Int("bitrate", 4000, "x264enc の目標ビットレート（kbps）。VA-API（CQP）では使わない")
	maxWidth := flag.Int("max-width", 0, "0 より大きければ、これを超える幅は縮小する（縦横比は保つ）")
	encoder := flag.String("encoder", video.Auto, "auto（VA-API が使えれば VA-API、なければ x264enc）/ va / x264")
	textMethod := flag.String("text-method", "auto", "確定文字列の入力方法：auto（IBus が使えれば IBus、なければクリップボード）/ ibus / clipboard")
	pasteSpec := flag.String("paste-keys", "ctrl+v", "予備の方法（クリップボード）で貼り付けに使うキー（例 ctrl+v、ctrl+shift+v、shift+insert）")
	gst := flag.String("gst", "gst-launch-1.0", "gst-launch-1.0 の実行ファイル")
	cursorMode := flag.String("cursor", cursorAuto, "カーソルの扱い：auto（y2-capture が使えればメタデータで受けて手元で描く、使えなければ映像に描き込む）/ embedded（映像に描き込む）")
	captureBin := flag.String("capture-bin", "", "y2-capture の実行ファイル（空なら helper-linux と同じディレクトリの y2-capture）")
	debug := flag.Bool("debug", false, "デバッグログを出す（入力の種類と code。TEXT の内容は出さない）")
	flag.String(conffile.FlagName, "", "設定ファイル（指定するとそのファイルだけを読む。none で読まない。既定は "+strings.Join(conffile.Paths("helper"), " と ")+"）")
	confFiles, err := conffile.Load(flag.CommandLine, "helper", os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "起動を拒否しました:", err)
		os.Exit(2)
	}
	flag.Parse()

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	log.Info("設定ファイル", "files", confFiles)

	paste, err := inject.PasteKeys(*pasteSpec)
	if err != nil {
		log.Error("貼り付けキーの指定が不正です", "err", err)
		os.Exit(2)
	}
	if *fps < 1 || *fps > 60 {
		log.Error("fps は 1〜60 で指定してください", "fps", *fps)
		os.Exit(2)
	}
	vw, vh, err := parseSize(*virtualSize)
	if err != nil {
		log.Error("-virtual-size が不正です", "err", err)
		os.Exit(2)
	}
	switch *capture {
	case mutter.CaptureAuto, mutter.CaptureMonitor, mutter.CaptureVirtual:
	default:
		log.Error("-capture は auto / monitor / virtual のどれかです", "capture", *capture)
		os.Exit(2)
	}
	switch *encoder {
	case video.Auto, video.VA, video.X264:
	default:
		log.Error("-encoder は auto / va / x264 のどれかです", "encoder", *encoder)
		os.Exit(2)
	}
	switch *textMethod {
	case "auto", "ibus", "clipboard":
	default:
		log.Error("-text-method は auto / ibus / clipboard のどれかです", "text_method", *textMethod)
		os.Exit(2)
	}
	if _, err := exec.LookPath(*gst); err != nil {
		log.Error("gst-launch-1.0 が見つかりません（scripts/setup-helper-linux.sh を参照）", "err", err)
		os.Exit(1)
	}
	if *cursorMode != cursorAuto && *cursorMode != cursorEmbedded {
		log.Error("-cursor は auto / embedded のどちらかです", "cursor", *cursorMode)
		os.Exit(2)
	}
	capPath := ""
	if *cursorMode == cursorAuto {
		capPath = findCapture(*captureBin, log)
	}

	h := &helper{
		log: log,
		opener: &mutter.Opener{Capture: *capture, Monitor: *monitor, Log: log,
			VirtualWidth: vw, VirtualHeight: vh, VirtualRefresh: float64(*fps)},
		enc: &video.Encoder{Gst: *gst, Capture: capPath, Choice: *encoder, Log: log,
			Params: video.Params{FPS: *fps, BitrateKbps: *bitrate, MaxWidth: *maxWidth}},
		paste:      paste,
		textMethod: *textMethod,
	}
	if *textMethod != "clipboard" {
		state, err := ibus.StatePath()
		if err != nil {
			log.Error("IBus のエンジンの記録の場所が分かりません", "err", err)
			os.Exit(1)
		}
		h.keeper = newKeeper(state, log)
		// 前回の異常終了で IBus のエンジンを戻し損ねていれば、登録しない接続で戻す
		if err := h.keeper.Recover(); err != nil {
			log.Warn("前回の IBus のエンジンの記録を確かめられません", "err", err)
		}
		// エンジンを登録し、終了まで登録したままにする（失敗しても、画面共有の開始時にもう一度試す）
		if err := h.keeper.Open(); err != nil {
			log.Warn("IBus にエンジンを登録できません（画面共有の開始時にもう一度試します）", "err", err)
		}
	}

	l, err := ipc.Listen(*sock)
	if err != nil {
		log.Error("ソケットを開けません", "err", err)
		os.Exit(1)
	}
	log.Info("待ち受け開始", "socket", *sock, "backend", h.opener.Name(), "encoder", *encoder,
		"capture", *capture, "cursor", orDefault(capPath, "embedded"), "monitor", orDefault(*monitor, "主モニタ"), "virtual_size", fmt.Sprintf("%dx%d", vw, vh), "text_method", *textMethod, "dbus", os.Getenv("DBUS_SESSION_BUS_ADDRESS"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); l.Close() }()

	var busy atomic.Bool
	closedByUser := make(chan struct{})
	go func() {
		<-closedByUser
		stop()
	}()
	for {
		c, err := ipc.AcceptChecked(l)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			log.Warn("接続を拒否しました", "err", err)
			continue
		}
		if !busy.CompareAndSwap(false, true) {
			log.Warn("既にゲートウェイが接続中のため、新しい接続を閉じます")
			c.Close()
			continue
		}
		go func() {
			defer busy.Store(false)
			if err := h.serve(ctx, c); errors.Is(err, errClosedByUser) {
				close(closedByUser)
				return
			} else if err != nil {
				log.Error("セッションを開始できません。3 秒後に次の接続を受け付けます", "err", err)
				time.Sleep(3 * time.Second)
			}
		}()
	}
	// serve の後片付け（全解放とセッションの停止）が終わるのを待つ
	for i := 0; i < 50 && busy.Load(); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if h.keeper != nil {
		// 登録した接続を閉じる。閉じるとグローバルエンジンが外れるので、登録しない接続で確かめて設定し直す
		if err := h.keeper.Close(); err != nil {
			log.Warn("IBus のエンジンを戻せませんでした。入力ソースを選び直してください", "err", err)
		}
	}
	select {
	case <-closedByUser:
		log.Warn("画面共有のセッションが外から閉じられたため終了します（再開するには、もう一度起動してください）")
		os.Exit(exitClosedByUser)
	default:
	}
	log.Info("終了しました")
}

// defaultVirtualSize は仮想モニタの大きさの既定値。理由は次のとおり。
// iPhone の横向きの画面で GNOME の標準の文字が読める大きさで、x264 の負荷が小さい 1280×720（16:9、拡大率 1）。
const defaultVirtualSize = "1280x720"

// parseSize は「幅x高さ」を読む。幅と高さは偶数で、320×240〜3840×2160。
func parseSize(v string) (int, int, error) {
	var w, h int
	if n, err := fmt.Sscanf(v, "%dx%d", &w, &h); err != nil || n != 2 || fmt.Sprintf("%dx%d", w, h) != v {
		return 0, 0, fmt.Errorf("「幅x高さ」の形で指定してください（例 1280x720）: %q", v)
	}
	if w < 320 || h < 240 || w > 3840 || h > 2160 || w%2 != 0 || h%2 != 0 {
		return 0, 0, fmt.Errorf("大きさは 320x240〜3840x2160 の偶数です: %q", v)
	}
	return w, h, nil
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// -cursor の値
const (
	cursorAuto     = "auto"
	cursorEmbedded = "embedded"
)

// findCapture は y2-capture を探し、--check（必要な GStreamer の要素があるか）が通ればそのパスを返す。使えなければ空。
func findCapture(flagPath string, log *slog.Logger) string {
	p := flagPath
	if p == "" {
		exe, err := os.Executable()
		if err != nil {
			log.Warn("y2-capture の場所が分かりません。カーソルは映像に描き込みます", "err", err)
			return ""
		}
		p = filepath.Join(filepath.Dir(exe), "y2-capture")
	}
	if _, err := os.Stat(p); err != nil {
		log.Warn("y2-capture がありません。カーソルは映像に描き込みます（capture/ で make install するか、scripts/install-user-units.sh で作られます）", "path", p)
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, p, "--check").CombinedOutput(); err != nil {
		log.Warn("y2-capture を使えません。カーソルは映像に描き込みます", "path", p, "err", err, "out", strings.TrimSpace(string(out)))
		return ""
	}
	return p
}

type helper struct {
	log           *slog.Logger
	opener        backend.Opener
	captureBroken atomic.Bool // y2-capture が使えなくなった（以後のセッションは映像に描き込む）
	enc           *video.Encoder
	paste         []uint32
	textMethod    string       // -text-method
	keeper        *ibus.Keeper // IBus のエンジンを登録した接続（-text-method clipboard なら nil）
}

func newKeeper(state string, log *slog.Logger) *ibus.Keeper {
	return &ibus.Keeper{
		Connect: func(onChanged func(string)) (ibus.Registered, error) {
			addr, err := ibus.Address()
			if err != nil {
				return nil, err
			}
			return ibus.Connect(addr, onChanged)
		},
		Dial: func() (ibus.Plain, error) {
			addr, err := ibus.Address()
			if err != nil {
				return nil, err
			}
			return ibus.Dial(addr)
		},
		State:          state,
		Log:            log,
		EnsureTries:    5,
		EnsureInterval: 200 * time.Millisecond,
		FocusWait:      300 * time.Millisecond,
	}
}

// capture は 1 回の画面共有（capture_start から capture_stop まで）。
type capture struct {
	sess    backend.Session
	in      *inject.Injector
	cancel  context.CancelFunc
	encDone chan struct{}
	ibusOn  bool // IBus のグローバルエンジンを切り替えた（終了時に Keeper.Stop で戻す）

	// 確定文字列の入れ方（ipc.TextMethod*）。method はこのセッションの現在の方法、methods は使える方法
	method    string
	methods   []string
	committer inject.TextCommitter // IBus 方式で使う渡し先

	// ホストのカーソル（cursor_metadata）。cursorModes はこのセッションで使える描き方（ipc.CursorMode*）
	cursorModes []string
	moves       cursor.HostMoves // 注入したポインタの位置（ホスト側で動いたかの判断用）
	cmu         sync.Mutex       // 以下を守る
	cursorMode  string           // 今の描き方
	fw, fh      int              // y2-capture が知らせた映像の元の大きさ
	badShapes   map[uint32]bool  // IPC のメッセージにできなかった形（その形の状態は「描かない」で送る）
}

// onCursor は y2-capture のカーソルのメッセージを IPC のメッセージにしてゲートウェイへ送る（エンコーダのゴルーチンから呼ばれる）。
func (cp *capture) onCursor(c *ipc.Conn, log *slog.Logger, ev cursor.Event) {
	cp.cmu.Lock()
	defer cp.cmu.Unlock()
	switch v := ev.(type) {
	case cursor.Format:
		cp.fw, cp.fh = v.Width, v.Height
	case cursor.Shape:
		s, err := cursor.ToIPC(v, cp.fw, cp.fh)
		if err != nil {
			if !cp.badShapes[v.ID] && len(cp.badShapes) < 1024 {
				log.Warn("カーソルの形を送れません（この形の間は描きません）", "id", v.ID, "size", fmt.Sprintf("%dx%d", v.Width, v.Height), "err", err)
				cp.badShapes[v.ID] = true
			}
			return
		}
		delete(cp.badShapes, v.ID)
		if err := c.Send(s); err != nil {
			log.Debug("カーソルの形を送れません", "err", err)
		}
	case cursor.State:
		if cp.cursorMode != ipc.CursorModeClient {
			return // 映像に重ねている間は状態を送らない（切り替えたときに「描かない」を送った）
		}
		if cp.badShapes[v.ShapeID] {
			v.Visible, v.ShapeID = false, 0
		}
		moved := v.Visible && cp.moves.Moved(v.X, v.Y, cp.fw, cp.fh)
		if err := c.Send(cursor.StateToIPC(v, cp.fw, cp.fh, moved)); err != nil {
			log.Debug("カーソルの状態を送れません", "err", err)
		}
	}
}

// errClosedByUser は、セッションが外から閉じられたこと。
var errClosedByUser = errors.New("セッションが外から閉じられました")

// startCapture は画面共有を始める：Mutter のセッション、エンコーダ、IBus のエンジン。
// closedByUser は、セッションが外から閉じられたときに呼ばれる。
func (h *helper) startCapture(ctx context.Context, c *ipc.Conn, closedByUser func()) (*capture, error) {
	if mo, ok := h.opener.(*mutter.Opener); ok {
		mo.CursorMode = mutter.CursorEmbedded
		if h.enc.Capture != "" && !h.captureBroken.Load() {
			mo.CursorMode = mutter.CursorMetadata
		}
	}
	sess, err := h.opener.Open(ctx)
	if err != nil {
		return nil, err
	}
	st := sess.Stream()
	h.log.Info("画面共有のセッションを開始しました（GNOME の上部バーに表示が出ます）",
		"monitor", st.Name, "virtual", st.Virtual, "size", fmt.Sprintf("%dx%d", st.Width, st.Height),
		"pointer", fmt.Sprintf("%.0fx%.0f", st.PointerWidth, st.PointerHeight), "node", st.Node, "cursor_metadata", st.CursorMetadata)
	cp := &capture{sess: sess, in: inject.New(sess, h.log, h.paste), encDone: make(chan struct{}), badShapes: map[uint32]bool{}}
	h.setupText(cp)
	if cm, ok := cp.committer.(*ibus.Committer); ok {
		// ホストの入力ソースが外から変えられていて戻したことを、ゲートウェイ経由でクライアントへ知らせる（2026-12-19 追加）
		cm.OnReassert = func() {
			if err := c.Send(&ipc.Control{Kind: ipc.CtrlIMEReverted}); err != nil {
				h.log.Debug("ime_reverted を送れません", "err", err)
			}
		}
	}
	// y2-capture の経路では、手元で描く（client）で始め、接続を切らずに映像に重ねる（embedded）へ切り替えられる。
	// Mutter が映像に描き込む経路（y2-capture が使えない）では、embedded だけ
	cp.cursorMode, cp.cursorModes = ipc.CursorModeEmbedded, []string{ipc.CursorModeEmbedded}
	if st.CursorMetadata {
		cp.cursorMode, cp.cursorModes = ipc.CursorModeClient, []string{ipc.CursorModeClient, ipc.CursorModeEmbedded}
		h.enc.SetEmbed(false)
	}
	h.enc.OnCursor = func(ev cursor.Event) { cp.onCursor(c, h.log, ev) }

	cctx, cancel := context.WithCancel(ctx)
	cp.cancel = cancel
	go func() {
		defer close(cp.encDone)
		err := h.enc.Run(cctx, st, func(i video.Info) {
			h.log.Info("映像のパラメータ", "encoder", i.Encoder, "size", fmt.Sprintf("%dx%d", i.Width, i.Height), "fps", i.FPS)
			_ = c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: i.Width, Height: i.Height, FPS: i.FPS, Encoder: i.Encoder})
		}, func(f video.Frame) error {
			return c.Send(&ipc.VideoFrame{PTSMicros: f.PTSMicro, Keyframe: f.Keyframe, Data: f.Data})
		})
		if err != nil && cctx.Err() == nil {
			if errors.Is(err, video.ErrCaptureBroken) {
				// 以後は映像に描き込む方式（ゲートウェイの再接続で、描き込む方式のセッションを作り直す）
				h.captureBroken.Store(true)
				h.log.Warn("y2-capture が使えないため、カーソルを映像に描き込む方式に戻します。接続を閉じて、セッションを作り直します", "err", err)
			} else {
				// 映像を送れない状態で続けない。接続を閉じ、ゲートウェイの再接続（capture_start の送り直し）で始め直す
				h.log.Warn("映像の送出を停止しました。接続を閉じます", "err", err)
			}
			c.Close()
		}
	}()
	go func() {
		select {
		case <-sess.Done():
			closedByUser()
		case <-cctx.Done():
		}
	}()
	return cp, nil
}

// setupText は確定文字列の入れ方を決める。既定は IBus 方式。IBus が使えなければクリップボード方式だけにする。
func (h *helper) setupText(cp *capture) {
	if h.keeper == nil {
		h.log.Info("確定文字列はクリップボード経由で入力します（-text-method clipboard。クリップボードの内容は上書きされます）")
		cp.methods = []string{ipc.TextMethodClipboard}
		cp.method = ipc.TextMethodClipboard
		return
	}
	committer, err := h.keeper.Start()
	switch {
	case err == nil:
		cp.ibusOn = true
		cp.committer = committer
		cp.methods = []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}
		if h.textMethod == "ibus" {
			cp.methods = []string{ipc.TextMethodIBus} // クリップボードは使わない
		}
	case h.textMethod == "ibus":
		h.log.Error("IBus のエンジンを使えません。確定文字列は入力しません（-text-method ibus）", "err", err)
		cp.committer = failCommitter{err}
		cp.methods = []string{ipc.TextMethodIBus}
	default:
		h.log.Warn("IBus のエンジンを使えないため、確定文字列はクリップボード方式（内容は上書きされます）だけで入力します", "err", err)
		cp.methods = []string{ipc.TextMethodClipboard}
	}
	h.setTextMethod(cp, cp.methods[0])
}

// setTextMethod は、このセッションの確定文字列の入れ方を method にする（使えない方法なら変えない）。
func (h *helper) setTextMethod(cp *capture, method string) {
	if !slices.Contains(cp.methods, method) {
		// 新しいセッションではゲートウェイが既定（ibus）を求めるので、IBus が使えない環境では毎回ここを通る
		h.log.Info("求められた確定文字列の入れ方は使えないため、変えません", "requested", method, "method", cp.method, "methods", cp.methods)
		return
	}
	cp.method = method
	if method == ipc.TextMethodIBus {
		cp.in.SetTextCommitter(cp.committer)
		h.log.Info("確定文字列の入れ方：IBus（クリップボードは使いません）")
		h.clearClipboard(cp, "IBus 方式に戻した")
		return
	}
	cp.in.SetTextCommitter(nil)
	h.log.Warn("確定文字列の入れ方：クリップボード（貼り付けのたびにクリップボードの内容を上書きします）")
}

// sendTextMethod は、現在の確定文字列の入れ方と使える方法をゲートウェイへ知らせる。
func sendTextMethod(c *ipc.Conn, cp *capture) {
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: cp.method, Methods: cp.methods})
}

// sendScrollPref は、ホストのタッチパッドの「自然なスクロール」の設定をゲートウェイへ知らせる（scroll_pref）。
// クライアントは 2 本指のスクロールの向きをこれに合わせる。Mutter の NotifyPointerAxis で注入するスクロールには、
// ホストの「自然なスクロール」の設定が効かない（libinput の設定で、物理的な機器にだけ効く）と考えられるため。
// 読めなければ知らせない（クライアントは既定の向きを使う）
func (h *helper) sendScrollPref(c *ipc.Conn) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gsettings", "get", "org.gnome.desktop.peripherals.touchpad", "natural-scroll").Output()
	v := strings.TrimSpace(string(out))
	if err != nil || (v != "true" && v != "false") {
		h.log.Warn("ホストのスクロールの向きの設定を読めません（クライアントの既定の向きを使います）", "err", err, "value", v)
		return
	}
	natural := v == "true"
	h.log.Info("ホストのスクロールの向き（タッチパッドの自然なスクロール）", "natural", natural)
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlScrollPref, Natural: &natural})
}

type failCommitter struct{ err error }

func (f failCommitter) CommitText(string) error { return f.err }

// stopCapture は画面共有を止める：押下中の入力の解放、エンコーダ、IBus のエンジンの復元、Mutter のセッション。
func (h *helper) stopCapture(cp *capture, reason string) {
	h.log.Info(reason+"ため押下中の入力をすべて解放しました", "released", cp.in.ReleaseAll())
	cp.cancel()
	select {
	case <-cp.encDone:
	case <-time.After(5 * time.Second):
		h.log.Warn("エンコーダの停止を待ちきれませんでした")
	}
	if cp.ibusOn {
		// グローバルエンジンを元に戻す。登録した接続は閉じない（閉じるとエンジンが外れるため）
		if err := h.keeper.Stop(); err != nil {
			h.log.Warn("IBus のエンジンを戻せません", "err", err)
		}
	}
	h.clearClipboard(cp, "画面共有を止める")
	if err := cp.sess.Close(); err != nil {
		h.log.Warn("セッションの停止でエラー", "err", err)
	}
	h.log.Info("画面共有のセッションを止めました")
}

// clearClipboard は、確定文字列のためにクリップボードへ書いた内容がまだ使われていれば、空の内容で上書きする。
// 内容と長さはログに書かない。
func (h *helper) clearClipboard(cp *capture, why string) {
	cleared, err := cp.in.ClearClipboard()
	switch {
	case err != nil:
		h.log.Warn("確定文字列のために書いたクリップボードを空にできません", "when", why, "err", err)
	case cleared:
		h.log.Info("確定文字列のために書いたクリップボードを空にしました", "when", why)
	}
}

// serve は 1 つのゲートウェイの接続を受け持つ。capture_start から capture_stop までの間だけ画面共有のセッションを持つ。
func (h *helper) serve(ctx context.Context, nc net.Conn) error {
	defer nc.Close()
	caps := []string{ipc.CapTextInput, ipc.CapCaptureOnDemand, ipc.CapTextMethodSelect}
	if h.enc.Capture != "" && !h.captureBroken.Load() {
		// y2-capture が使える（使えなくなったら接続を閉じるので、次の接続では宣言しない）
		caps = append(caps, ipc.CapCursorMetadata)
	}
	c, err := ipc.Handshake(nc, ipc.Hello{
		Role:         ipc.RoleHelper,
		Platform:     ipc.PlatformLinuxWayland,
		Capabilities: caps,
	}, 3*time.Second)
	if err != nil {
		h.log.Error("ハンドシェイクに失敗。切断します", "err", err)
		return nil
	}
	h.log.Info("ゲートウェイが接続しました（クライアントが接続するまで画面共有は始めません）")
	defer h.log.Info("ゲートウェイとの接続が終了しました")
	stop := context.AfterFunc(ctx, func() { c.Close() }) // シグナルで終了するときは Recv を止める
	defer stop()

	var cp *capture
	var closed atomic.Bool
	defer func() {
		if cp != nil {
			reason := "IPC 切断の"
			if ctx.Err() != nil {
				reason = "終了の"
			}
			h.stopCapture(cp, reason)
		}
	}()
	for {
		m, err := c.Recv()
		if err != nil {
			if ctx.Err() == nil && !closed.Load() && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				h.log.Error("不正なメッセージを受信。切断します", "err", err)
			}
			break
		}
		if ctl, ok := m.(*ipc.Control); ok && (ctl.Kind == ipc.CtrlCaptureStart || ctl.Kind == ipc.CtrlCaptureStop) {
			switch {
			case ctl.Kind == ipc.CtrlCaptureStart && cp == nil:
				h.log.Info("画面共有の開始を求められました（クライアントが接続しました）")
				cp, err = h.startCapture(ctx, c, func() { closed.Store(true); c.Close() })
				if err != nil {
					h.log.Error("画面共有のセッションを開始できません", "err", err)
					cp = nil
				} else {
					sendTextMethod(c, cp)
					h.sendScrollPref(c)
					sendCursorMode(c, cp)
				}
			case ctl.Kind == ipc.CtrlCaptureStop && cp != nil:
				h.log.Info("画面共有の停止を求められました（クライアントがいなくなりました）")
				h.stopCapture(cp, "画面共有の停止の")
				cp = nil
			}
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlSetTextMethod {
			// クライアントの切り替えボタン。セッションの間だけ有効（新しいセッションではゲートウェイが ibus を求める）
			if cp != nil {
				h.log.Info("確定文字列の入れ方の切り替えを求められました", "method", ctl.Method)
				h.setTextMethod(cp, ctl.Method)
				sendTextMethod(c, cp)
			}
			continue
		}
		if ctl, ok := m.(*ipc.Control); ok && ctl.Kind == ipc.CtrlSetCursorMode {
			// クライアントの設定「ホストのカーソルを手元で描く」。接続を切らずに切り替える
			if cp != nil {
				h.setCursorMode(c, cp, ctl.Mode)
				sendCursorMode(c, cp)
			}
			continue
		}
		if cp == nil {
			if _, isCtl := m.(*ipc.Control); !isCtl {
				h.log.Debug("画面共有をしていないため入力を捨てました", "type", fmt.Sprintf("%T", m))
			}
			continue
		}
		h.handle(cp, m)
	}
	if closed.Load() {
		return errClosedByUser
	}
	return nil
}

// sendCursorMode は、カーソルの描き方をゲートウェイへ知らせる（cursor_metadata を宣言した接続だけ）。
func sendCursorMode(c *ipc.Conn, cp *capture) {
	if !c.Local().Has(ipc.CapCursorMetadata) {
		return
	}
	cp.cmu.Lock()
	mode := cp.cursorMode
	cp.cmu.Unlock()
	_ = c.Send(&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: mode, Modes: cp.cursorModes})
}

// setCursorMode は描き方を切り替える（使えない描き方は無視する）。
//   - embedded：y2-capture にカーソルを映像に重ねさせ、クライアントへは「描かない」を送る（以後、状態は送らない）
//   - client：重ねるのをやめ、y2-capture に今の形と状態を送り直させる
//
// 形は、どちらの描き方でも送り続ける（ゲートウェイが覚えている形と、y2-capture が送り済みとみなす形を食い違わせない）。
func (h *helper) setCursorMode(c *ipc.Conn, cp *capture, mode string) {
	if !slices.Contains(cp.cursorModes, mode) {
		h.log.Info("使えないカーソルの描き方を求められました", "want", mode, "modes", cp.cursorModes)
		return
	}
	cp.cmu.Lock()
	prev := cp.cursorMode
	cp.cursorMode = mode
	if mode == ipc.CursorModeEmbedded && prev != mode {
		// 「描かない」（位置は意味を持たないので中央）。cmu を持って送り、状態の送信と順序を保つ
		_ = c.Send(&ipc.CursorState{X: 0.5, Y: 0.5})
	}
	cp.cmu.Unlock()
	if prev == mode {
		return
	}
	h.log.Info("カーソルの描き方を切り替えました", "mode", mode)
	h.enc.SetEmbed(mode == ipc.CursorModeEmbedded)
	if mode == ipc.CursorModeClient {
		h.enc.ResendCursor()
	}
}

func (h *helper) handle(cp *capture, m ipc.Message) {
	in := cp.in
	var err error
	switch v := m.(type) {
	case *ipc.Motion:
		cp.moves.Injected(v.X, v.Y)
		err = in.Motion(v.X, v.Y)
	case *ipc.Button:
		h.log.Debug("BUTTON", "seq", v.N, "buttons", v.Buttons)
		cp.moves.Injected(v.X, v.Y)
		err = in.Button(v.X, v.Y, v.Buttons)
	case *ipc.Wheel:
		h.log.Debug("WHEEL", "seq", v.N, "dx", v.DX, "dy", v.DY)
		cp.moves.Injected(v.X, v.Y)
		err = in.Wheel(v.X, v.Y, v.DX, v.DY)
	case *ipc.Key:
		// 文字のキーは伏せる（キー入力として送る欄のパスワードなどがログに残らないように）
		h.log.Debug("KEY", "seq", v.N, "code", keymap.LogName(v.Code), "down", v.Down)
		err = in.Key(v.Code, v.Down)
	case *ipc.Text:
		// 内容はログに出さない（長さだけ）
		h.log.Debug("TEXT", "seq", v.N, "bytes", len(v.Text))
		err = in.Text(v.Text)
	case *ipc.Control:
		switch v.Kind {
		case ipc.CtrlKeyframeRequest:
			// y2-capture の経路では次のフレームをキーフレームにさせる。pipewiresrc の経路は GOP（1 秒）で IDR が届く
			h.log.Debug("キーフレーム要求")
			h.enc.RequestKeyframe()
		case ipc.CtrlReleaseAll:
			h.log.Info("release_all を受信しました", "released", in.ReleaseAll())
		case ipc.CtrlSetVideo:
			h.log.Warn("set_video には対応していません（-fps・-max-width で起動時に指定してください）",
				"size", fmt.Sprintf("%dx%d", v.Width, v.Height), "fps", v.FPS)
		}
	}
	if err != nil {
		h.log.Warn("入力の注入に失敗しました", "type", fmt.Sprintf("%T", m), "err", err)
	}
}
