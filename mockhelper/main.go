// mockhelper は実ヘルパーの代わりに動くモック（IPC v1）。
// ffmpeg のテスト映像（testsrc2）を H.264 で送り、受け取った入力イベントを標準出力に表示する。
// 押下中のキー・ボタンを追跡し、release_all を受けたとき・IPC が切れたときに「解放した」ことを表示する
// （実ヘルパーはここで実際に解放イベントを注入する）。画面取得・入力注入は一切行わない。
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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/ipc"
)

// textMethods は -text-methods（確定文字列の入れ方として知らせる一覧）。
var textMethods []string

// imeReverted は -ime-reverted（確定文字列を受けるたびに、ホストの入力ソースを戻したことにして ime_reverted を送る。
// クライアントが知らせを接続ごとに一度だけ出すことの確認用。2026-12-19 追加）
var imeReverted bool

// naturalScroll は -natural-scroll（scroll_pref で知らせるホストのスクロールの向き）。
var naturalScroll bool

// cursorModes は -cursor（cursor_mode で知らせる描き方の一覧。空なら cursor_metadata を宣言しない）。
// cursorHostMove は -cursor-host-move（ホスト側でカーソルが動いたことにする間隔）。
var (
	cursorModes    []string
	cursorHostMove time.Duration
)

func main() {
	defSock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	sock := flag.String("socket", defSock, "待ち受ける IPC ソケット")
	ffmpeg := flag.String("ffmpeg", "ffmpeg", "ffmpeg の実行ファイル")
	width := flag.Int("width", 1280, "映像の幅")
	height := flag.Int("height", 720, "映像の高さ")
	fps := flag.Int("fps", 30, "フレームレート")
	debug := flag.Bool("debug", false, "デバッグログを出す")
	methods := flag.String("text-methods", "ibus,clipboard", "確定文字列の入れ方として知らせる一覧（先頭が既定。例 clipboard で「IBus が使えない」状態を模す）")
	flag.BoolVar(&imeReverted, "ime-reverted", false, "確定文字列を受けるたびに ime_reverted（ホストの入力ソースを戻した）を送る")
	flag.BoolVar(&naturalScroll, "natural-scroll", true, "scroll_pref で知らせる「自然なスクロール」の設定")
	cursorFlag := flag.String("cursor", "client,embedded", "カーソルの描き方として知らせる一覧（先頭が最初の描き方。none なら cursor_metadata を宣言しない）")
	flag.DurationVar(&cursorHostMove, "cursor-host-move", 3*time.Second, "ホスト側でカーソルが動いたことにする間隔（0 でしない）")
	flag.Parse()
	if *cursorFlag != "none" {
		cursorModes = strings.Split(*cursorFlag, ",")
		if err := (&ipc.Control{Kind: ipc.CtrlCursorMode, Mode: cursorModes[0], Modes: cursorModes}).Validate(); err != nil {
			fmt.Fprintln(os.Stderr, "-cursor:", err)
			os.Exit(2)
		}
	}
	textMethods = strings.Split(*methods, ",")
	if err := (&ipc.Control{Kind: ipc.CtrlTextMethod, Method: textMethods[0], Methods: textMethods}).Validate(); err != nil {
		fmt.Fprintln(os.Stderr, "-text-methods:", err)
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	if _, err := exec.LookPath(*ffmpeg); err != nil {
		log.Error("ffmpeg が見つかりません（scripts/setup-ubuntu.sh を参照）", "err", err)
		os.Exit(1)
	}
	params := VideoParams{Width: *width, Height: *height, FPS: *fps}
	if err := (&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: params.Width, Height: params.Height, FPS: params.FPS}).Validate(); err != nil {
		log.Error("映像パラメータが不正です", "err", err)
		os.Exit(1)
	}

	l, err := ipc.Listen(*sock)
	if err != nil {
		log.Error("ソケットを開けません", "err", err)
		os.Exit(1)
	}
	log.Info("待ち受け開始", "socket", *sock)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); l.Close() }()

	var busy atomic.Bool
	for {
		c, err := ipc.AcceptChecked(l)
		if err != nil {
			if ctx.Err() != nil {
				return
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
			serve(ctx, c, *ffmpeg, params, log)
		}()
	}
}

func serve(ctx context.Context, nc net.Conn, ffmpeg string, params VideoParams, log *slog.Logger) {
	defer nc.Close()
	caps := []string{ipc.CapTextInput, ipc.CapInputEcho, ipc.CapTextMethodSelect}
	if cursorModes != nil {
		caps = append(caps, ipc.CapCursorMetadata)
	}
	c, err := ipc.Handshake(nc, ipc.Hello{
		Role:         ipc.RoleHelper,
		Platform:     ipc.PlatformMock,
		Capabilities: caps,
	}, 3*time.Second)
	if err != nil {
		log.Error("ハンドシェイクに失敗。切断します", "err", err)
		return
	}
	log.Info("ゲートウェイが接続しました")
	defer log.Info("ゲートウェイとの接続が終了しました")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	sendInfo := func(p VideoParams) error {
		return c.Send(&ipc.Control{Kind: ipc.CtrlVideoInfo, Width: p.Width, Height: p.Height, FPS: p.FPS})
	}
	if err := sendInfo(params); err != nil {
		return
	}
	// 確定文字列の入れ方（モックは実際には入力しない。切り替えの往復と、クライアントの表示の確認用）
	textMethod := textMethods[0]
	sendTextMethod := func() error {
		return c.Send(&ipc.Control{Kind: ipc.CtrlTextMethod, Method: textMethod, Methods: textMethods})
	}
	if err := sendTextMethod(); err != nil {
		return
	}
	if err := c.Send(&ipc.Control{Kind: ipc.CtrlScrollPref, Natural: &naturalScroll}); err != nil {
		return
	}
	var cur *mockCursor
	if cursorModes != nil {
		cur = newMockCursor(c.Send, cursorModes, params.Width, params.Height)
		if err := cur.start(); err != nil {
			return
		}
		go cur.runHostMoves(ctx.Done(), cursorHostMove)
	}
	moved := func(x, y float32) {
		if cur != nil {
			cur.injected(x, y)
		}
	}

	var frameNo uint64
	var fpsMu sync.Mutex
	curFPS := params.FPS
	enc := NewEncoder(ffmpeg, params, log, func(au AccessUnit) error {
		fpsMu.Lock()
		pts := frameNo * 1_000_000 / uint64(curFPS)
		frameNo++
		fpsMu.Unlock()
		return c.Send(&ipc.VideoFrame{PTSMicros: pts, Keyframe: au.Keyframe, Data: au.Data})
	})
	go func() {
		if err := enc.Run(ctx); err != nil {
			log.Warn("映像の送出を停止", "err", err)
		}
		cancel()
		c.Close()
	}()

	echo := newEchoer(c)
	go echo.run(ctx)

	held := newHeldState()
	// IPC が切れたら、ゲートウェイからの release_all を待たずに自分で全解放する
	defer func() {
		if s := held.releaseAll(); s != "" {
			log.Info("IPC 切断のため押下中の入力をすべて解放しました", "released", s)
			fmt.Println("RELEASE_ALL (IPC 切断) " + s)
		}
	}()

	for {
		m, err := c.Recv()
		if err != nil {
			if ctx.Err() == nil && !ipc.IsClosed(err) && !errors.Is(err, io.EOF) {
				log.Error("不正なメッセージを受信。切断します", "err", err)
			}
			return
		}
		switch v := m.(type) {
		case *ipc.Motion:
			moved(v.X, v.Y)
			if s, ok := echo.motion(v); ok {
				fmt.Println(s)
			}
		case *ipc.Button:
			moved(v.X, v.Y)
			held.button(v.Buttons)
			s := fmt.Sprintf("BUTTON #%d x=%.3f y=%.3f buttons=%s", v.N, v.X, v.Y, describeButtons(v.Buttons))
			fmt.Println(s)
			echo.now(s)
		case *ipc.Wheel:
			moved(v.X, v.Y)
			s := fmt.Sprintf("WHEEL #%d x=%.3f y=%.3f delta=(%d,%d)", v.N, v.X, v.Y, v.DX, v.DY)
			fmt.Println(s)
			echo.now(s)
		case *ipc.Key:
			held.key(v.Code, v.Down)
			s := describeKey(v)
			fmt.Println(s)
			echo.now(s)
		case *ipc.Text:
			s := fmt.Sprintf("TEXT #%d %q method=%s", v.N, v.Text, textMethod)
			fmt.Println(s)
			echo.now(s)
			if imeReverted && textMethod == ipc.TextMethodIBus {
				fmt.Println("IME_REVERTED")
				_ = c.Send(&ipc.Control{Kind: ipc.CtrlIMEReverted})
			}
		case *ipc.Control:
			switch v.Kind {
			case ipc.CtrlSetCursorMode:
				if cur != nil {
					mode := cur.setMode(v.Mode)
					log.Info("カーソルの描き方の変更要求", "requested", v.Mode, "mode", mode)
					s := "CURSOR_MODE " + mode
					fmt.Println(s)
					echo.now(s)
				}
			case ipc.CtrlSetTextMethod:
				if slices.Contains(textMethods, v.Method) {
					textMethod = v.Method
				}
				log.Info("確定文字列の入れ方の変更要求", "requested", v.Method, "method", textMethod)
				fmt.Println("TEXT_METHOD " + textMethod)
				_ = sendTextMethod()
			case ipc.CtrlKeyframeRequest:
				log.Info("キーフレーム要求を受信")
				enc.RequestKeyframe()
			case ipc.CtrlReleaseAll:
				released := held.releaseAll()
				log.Info("release_all を受信しました", "released", released)
				s := "RELEASE_ALL " + released
				fmt.Println(s)
				echo.now(s)
			case ipc.CtrlSetVideo:
				p := VideoParams{Width: v.Width, Height: v.Height, FPS: v.FPS}
				log.Info("映像パラメータ変更要求", "size", fmt.Sprintf("%dx%d", p.Width, p.Height), "fps", p.FPS)
				fpsMu.Lock()
				// fps が変わっても pts が単調増加になるよう換算する
				frameNo = frameNo * uint64(p.FPS) / uint64(curFPS)
				curFPS = p.FPS
				fpsMu.Unlock()
				enc.SetParams(p)
				_ = sendInfo(p)
				if cur != nil {
					cur.setSize(p.Width, p.Height)
				}
			}
		}
	}
}

// ---- 入力の表示とエコー ----

func describeButtons(b uint8) string {
	names := []string{"left", "right", "middle", "back", "forward"}
	var out []string
	for i, n := range names {
		if b&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return "[" + strings.Join(out, ",") + "]"
}

func describeMods(m uint8) string {
	names := []string{"shift", "ctrl", "alt", "meta", "capslock"}
	var out []string
	for i, n := range names {
		if m&(1<<i) != 0 {
			out = append(out, n)
		}
	}
	return "[" + strings.Join(out, ",") + "]"
}

func describeKey(k *ipc.Key) string {
	dir := "up"
	if k.Down {
		dir = "down"
	}
	return fmt.Sprintf("KEY %s %s mods=%s #%d", k.Code, dir, describeMods(k.Mods), k.N)
}

// heldState は押下中のキーとボタン（実ヘルパーなら注入済みで未解放のもの）。
type heldState struct {
	mu      sync.Mutex
	keys    map[string]bool
	buttons uint8
}

func newHeldState() *heldState { return &heldState{keys: map[string]bool{}} }

func (h *heldState) key(code string, down bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if down {
		h.keys[code] = true
	} else {
		delete(h.keys, code)
	}
}

func (h *heldState) button(b uint8) {
	h.mu.Lock()
	h.buttons = b
	h.mu.Unlock()
}

// releaseAll は押下中のものをすべて解放したことにして、その内容を返す（何もなければ "keys=[] buttons=[]"）。
// 実ヘルパーはここで各キー・ボタンの解放を注入する。
func (h *heldState) releaseAll() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	keys := make([]string, 0, len(h.keys))
	for k := range h.keys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	s := fmt.Sprintf("keys=[%s] buttons=%s", strings.Join(keys, ","), describeButtons(h.buttons))
	clear(h.keys)
	h.buttons = 0
	return s
}

// echoer は受け取った入力の要約を input_echo でゲートウェイへ返す。
// ポインタ移動は 100ms ごとに最新のものだけ、それ以外は即時。
type echoer struct {
	c *ipc.Conn

	mu        sync.Mutex
	lastPrint time.Time
	pending   string
}

func newEchoer(c *ipc.Conn) *echoer { return &echoer{c: c} }

// motion はポインタ移動の要約を記録し、標準出力に出すべきなら (文字列, true) を返す（200ms に 1 回まで）。
// エコーは 100ms ごとに最新のものだけを返す。
func (e *echoer) motion(p *ipc.Motion) (string, bool) {
	s := fmt.Sprintf("MOTION x=%.3f y=%.3f", p.X, p.Y)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending = s
	if time.Since(e.lastPrint) > 200*time.Millisecond {
		e.lastPrint = time.Now()
		return s, true
	}
	return "", false
}

func (e *echoer) now(s string) {
	e.mu.Lock()
	e.pending = ""
	e.mu.Unlock()
	e.send(s)
}

func (e *echoer) send(s string) {
	if len(s) > ipc.MaxEchoLen {
		s = s[:ipc.MaxEchoLen]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	_ = e.c.Send(&ipc.Control{Kind: ipc.CtrlInputEcho, Text: s})
}

func (e *echoer) run(ctx context.Context) {
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.mu.Lock()
			s := e.pending
			e.pending = ""
			e.mu.Unlock()
			if s != "" {
				e.send(s)
			}
		}
	}
}
