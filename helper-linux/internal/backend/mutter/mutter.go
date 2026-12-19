// Package mutter は、GNOME の Mutter の API（org.gnome.Mutter.RemoteDesktop / ScreenCast）を直接使うバックエンド。
//
// 同じユーザーのプロセスなら承認なしで使える（docs/ARCHITECTURE.md）。画面共有中は GNOME の上部バーに表示が出る。
// セッションは自分の D-Bus 接続に結び付く。接続が切れると（ヘルパーの異常終了を含む）Mutter がセッションを閉じる。
package mutter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
)

const (
	rdBus     = "org.gnome.Mutter.RemoteDesktop"
	rdPath    = "/org/gnome/Mutter/RemoteDesktop"
	rdIface   = "org.gnome.Mutter.RemoteDesktop"
	rdSession = "org.gnome.Mutter.RemoteDesktop.Session"
	scBus     = "org.gnome.Mutter.ScreenCast"
	scPath    = "/org/gnome/Mutter/ScreenCast"
	scIface   = "org.gnome.Mutter.ScreenCast"
	scSession = "org.gnome.Mutter.ScreenCast.Session"
	scStream  = "org.gnome.Mutter.ScreenCast.Stream"
	dcBus     = "org.gnome.Mutter.DisplayConfig"
	dcPath    = "/org/gnome/Mutter/DisplayConfig"

	cursorEmbedded = 1 // カーソルを映像に描き込む（クライアントはカーソルを描かない）

	axisSourceContinuous = 1 << 3 // NotifyPointerAxis の flags：慣性スクロールなしの連続量
)

// カーソルの扱い（Opener.CursorMode。Mutter の ScreenCast の cursor-mode）。
const (
	CursorEmbedded = "embedded" // 映像に描き込む（既定）
	CursorHidden   = "hidden"   // 描かない
	CursorMetadata = "metadata" // 描かず、PipeWire のバッファのメタデータ（SPA_META_Cursor）で位置と形を渡す
)

// cursorModeValue は Opener.CursorMode を Mutter の値にする（空は embedded）。
func cursorModeValue(mode string) (uint32, error) {
	switch mode {
	case "", CursorEmbedded:
		return cursorEmbedded, nil
	case CursorHidden:
		return 0, nil
	case CursorMetadata:
		return 2, nil
	}
	return 0, fmt.Errorf("不明なカーソルの扱い: %q", mode)
}

// ClipboardMimeTypes は確定文字列を渡すときに提示する MIME 型。Xwayland のアプリ向けに X11 の型も含める。
var ClipboardMimeTypes = []string{"text/plain;charset=utf-8", "text/plain", "UTF8_STRING", "TEXT", "STRING"}

// 画面の取得の方式（Opener.Capture）。
const (
	CaptureAuto    = "auto"    // 物理モニタがなければ（ヘッドレスセッション）仮想モニタ、あれば物理モニタ
	CaptureMonitor = "monitor" // 物理モニタ（RecordMonitor）
	CaptureVirtual = "virtual" // 仮想モニタ（RecordVirtual）。画面共有の間だけ、指定の大きさのモニタが増える
)

// Opener は Mutter のセッションを作る。
type Opener struct {
	Capture string // CaptureAuto / CaptureMonitor / CaptureVirtual（空は auto）
	Monitor string // 物理モニタの connector 名。空なら主モニタ
	// VirtualWidth・VirtualHeight・VirtualRefresh は仮想モニタのモード（拡大率は 1）。
	VirtualWidth, VirtualHeight int
	VirtualRefresh              float64
	// CursorMode はカーソルの扱い（CursorEmbedded / CursorHidden / CursorMetadata。空は embedded）
	CursorMode string
	Log        *slog.Logger
}

func (o *Opener) Name() string { return "mutter" }

// Open は RemoteDesktop と、それに結び付けた ScreenCast のセッションを作り、モニタの取得を始める。
func (o *Opener) Open(ctx context.Context) (backend.Session, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("セッションバスに接続できません（DBUS_SESSION_BUS_ADDRESS を確認してください）: %w", err)
	}
	s := &session{conn: conn, log: o.Log, done: make(chan struct{})}
	ok := false
	defer func() {
		if !ok {
			_ = s.Close()
		}
	}()

	cursorMode, err := cursorModeValue(o.CursorMode)
	if err != nil {
		return nil, err
	}
	cs := conn.Object(dcBus, dcPath).Call(dcBus+".GetCurrentState", 0)
	if cs.Err != nil {
		return nil, fmt.Errorf("モニタの構成を取得できません（GNOME のセッションが動いていない可能性）: %w", cs.Err)
	}
	capture, err := ChooseCapture(o.Capture, cs.Body)
	if err != nil {
		return nil, err
	}
	var connector string
	var pw, ph float64
	if capture == CaptureMonitor {
		connector = o.Monitor
		if connector == "" {
			connector, err = PrimaryConnector(cs.Body)
			if err != nil {
				return nil, err
			}
		}
		if pw, ph, err = PointerExtent(cs.Body, connector); err != nil {
			return nil, err
		}
	} else {
		if o.VirtualWidth <= 0 || o.VirtualHeight <= 0 {
			return nil, errors.New("仮想モニタの大きさが指定されていません")
		}
		// 仮想モニタへの絶対座標は、ストリームの座標に論理モニタの位置を足すだけで使われる
		// （mutter の meta_screen_cast_virtual_stream_transform_position）。拡大率 1 なので、範囲はモードの大きさ
		pw, ph = float64(o.VirtualWidth), float64(o.VirtualHeight)
	}

	if err := conn.Object(rdBus, rdPath).Call(rdIface+".CreateSession", 0).Store(&s.rdPath); err != nil {
		return nil, fmt.Errorf("RemoteDesktop.CreateSession: %w", err)
	}
	s.rd = conn.Object(rdBus, s.rdPath)
	idv, err := s.rd.GetProperty(rdSession + ".SessionId")
	if err != nil {
		return nil, fmt.Errorf("SessionId を取得できません: %w", err)
	}
	sid, _ := idv.Value().(string)

	var scp dbus.ObjectPath
	if err := conn.Object(scBus, scPath).Call(scIface+".CreateSession", 0, map[string]dbus.Variant{
		"remote-desktop-session-id": dbus.MakeVariant(sid),
	}).Store(&scp); err != nil {
		return nil, fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	if capture == CaptureMonitor {
		if err := conn.Object(scBus, scp).Call(scSession+".RecordMonitor", 0, connector, map[string]dbus.Variant{
			"cursor-mode": dbus.MakeVariant(cursorMode),
		}).Store(&s.stPath); err != nil {
			return nil, fmt.Errorf("RecordMonitor(%q): %w", connector, err)
		}
	} else {
		if err := conn.Object(scBus, scp).Call(scSession+".RecordVirtual", 0,
			virtualProperties(o.VirtualWidth, o.VirtualHeight, o.VirtualRefresh, cursorMode)).Store(&s.stPath); err != nil {
			return nil, fmt.Errorf("RecordVirtual(%dx%d): %w", o.VirtualWidth, o.VirtualHeight, err)
		}
	}

	sig := make(chan *dbus.Signal, 64)
	conn.Signal(sig)
	for _, m := range [][]dbus.MatchOption{
		{dbus.WithMatchObjectPath(s.stPath), dbus.WithMatchInterface(scStream)},
		{dbus.WithMatchObjectPath(s.rdPath), dbus.WithMatchInterface(rdSession)},
	} {
		if err := conn.AddMatchSignal(m...); err != nil {
			return nil, err
		}
	}

	if err := s.rd.Call(rdSession+".Start", 0).Err; err != nil {
		return nil, fmt.Errorf("RemoteDesktop.Session.Start: %w", err)
	}
	s.started = true

	// PipeWire のノードが通知されるまで待つ
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	var node uint32
wait:
	for {
		select {
		case v := <-sig:
			if v.Path == s.stPath && v.Name == scStream+".PipeWireStreamAdded" && len(v.Body) == 1 {
				node, _ = v.Body[0].(uint32)
				break wait
			}
			if v.Path == s.rdPath && v.Name == rdSession+".Closed" {
				return nil, errors.New("開始の直後にセッションが閉じられました")
			}
		case <-timeout.C:
			return nil, errors.New("PipeWire のストリームが 10 秒以内に通知されません")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	w, h := 0, 0
	name := connector
	if capture == CaptureMonitor {
		if v, err := conn.Object(scBus, s.stPath).GetProperty(scStream + ".Parameters"); err == nil {
			if m, ok := v.Value().(map[string]dbus.Variant); ok {
				w, h = sizeOf(m["size"])
			}
		}
	} else {
		// 仮想モニタのストリームは Parameters を持たない。モードを固定したので、大きさはモードの大きさ
		w, h = o.VirtualWidth, o.VirtualHeight
		name = fmt.Sprintf("仮想モニタ %dx%d", w, h)
	}
	if w <= 0 || h <= 0 {
		return nil, errors.New("ストリームの大きさを取得できません")
	}
	s.stream = backend.Stream{Node: node, Width: w, Height: h, Name: name, Virtual: capture == CaptureVirtual,
		PointerWidth: pw, PointerHeight: ph, CursorMetadata: cursorMode == 2}

	// 確定文字列の注入に使う。失敗しても映像と入力は使えるので、警告にとどめる
	if err := s.rd.Call(rdSession+".EnableClipboard", 0, map[string]dbus.Variant{}).Err; err != nil {
		o.Log.Warn("クリップボードを有効にできません（確定文字列は注入できません）", "err", err)
	} else {
		s.clipboard = true
	}

	go s.dispatch(sig)
	ok = true
	return s, nil
}

// ChooseCapture は取得の方式を決める。auto なら、物理モニタ（connector が Meta- で始まらないもの）が
// なければ仮想モニタ、あれば物理モニタ（2026-12-15 決定：ヘッドレスセッションでは仮想モニタ、seat0 では物理モニタ）。
func ChooseCapture(capture string, body []any) (string, error) {
	switch capture {
	case CaptureMonitor, CaptureVirtual:
		return capture, nil
	case "", CaptureAuto:
		if len(PhysicalMonitors(body)) == 0 {
			return CaptureVirtual, nil
		}
		return CaptureMonitor, nil
	}
	return "", fmt.Errorf("取得の方式 %q は auto / monitor / virtual のどれかです", capture)
}

// PhysicalMonitors は GetCurrentState の応答から、物理モニタの connector 名を返す。
// Mutter の仮想モニタ（RecordVirtual で作られる）の connector 名は Meta-<番号>（mutter の meta-output-virtual.c）。
func PhysicalMonitors(body []any) []string {
	if len(body) < 2 {
		return nil
	}
	mons, _ := body[1].([][]any)
	var out []string
	for _, m := range mons {
		if len(m) == 0 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) == 0 {
			continue
		}
		if c, _ := spec[0].(string); c != "" && !strings.HasPrefix(c, "Meta-") {
			out = append(out, c)
		}
	}
	return out
}

// VirtualMonitors は GetCurrentState の応答から、仮想モニタ（Meta-<番号>）の connector 名を返す（試験の確認用）。
func VirtualMonitors(body []any) []string {
	if len(body) < 2 {
		return nil
	}
	mons, _ := body[1].([][]any)
	var out []string
	for _, m := range mons {
		if len(m) == 0 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) > 0 {
			if c, _ := spec[0].(string); strings.HasPrefix(c, "Meta-") {
				out = append(out, c)
			}
		}
	}
	return out
}

// modeSize は RecordVirtual のモードの size（D-Bus の (uu)）。
type modeSize struct{ W, H uint32 }

// VirtualProperties は RecordVirtual の引数。モードを 1 つに固定する（PipeWire の取り決めで大きさが変わらない）。
// カーソルは映像に描き込む。is-platform は指定しない（既定 false。Mutter 50.1 では画面共有の扱いの区別にだけ使う）。
func VirtualProperties(w, h int, refresh float64) map[string]dbus.Variant {
	return virtualProperties(w, h, refresh, cursorEmbedded)
}

// VirtualPropertiesCursor は、カーソルの扱い（CursorEmbedded / CursorHidden / CursorMetadata）を指定する VirtualProperties。
func VirtualPropertiesCursor(w, h int, refresh float64, mode string) (map[string]dbus.Variant, error) {
	v, err := cursorModeValue(mode)
	if err != nil {
		return nil, err
	}
	return virtualProperties(w, h, refresh, v), nil
}

// virtualProperties は、カーソルの扱い（Mutter の cursor-mode の値）を指定する VirtualProperties。
func virtualProperties(w, h int, refresh float64, cursorMode uint32) map[string]dbus.Variant {
	mode := map[string]dbus.Variant{
		"size":         dbus.MakeVariant(modeSize{uint32(w), uint32(h)}), // (uu)
		"is-preferred": dbus.MakeVariant(true),
	}
	if refresh > 0 {
		mode["refresh-rate"] = dbus.MakeVariant(refresh)
	}
	return map[string]dbus.Variant{
		"cursor-mode": dbus.MakeVariant(cursorMode),
		"modes":       dbus.MakeVariant([]map[string]dbus.Variant{mode}),
	}
}

// PrimaryConnector は DisplayConfig.GetCurrentState の応答から、主モニタ（primary の論理モニタ）の
// 最初のモニタの connector 名を返す。主モニタがなければ最初の論理モニタを使う。
func PrimaryConnector(body []any) (string, error) {
	if len(body) < 3 {
		return "", errors.New("GetCurrentState の応答が短すぎます")
	}
	lms, ok := body[2].([][]any)
	if !ok || len(lms) == 0 {
		return "", fmt.Errorf("論理モニタがありません（%T）", body[2])
	}
	pick := lms[0]
	for _, lm := range lms {
		if len(lm) > 4 {
			if p, _ := lm[4].(bool); p {
				pick = lm
				break
			}
		}
	}
	if len(pick) < 6 {
		return "", errors.New("論理モニタの形式が想定外です")
	}
	mons, ok := pick[5].([][]any)
	if !ok || len(mons) == 0 || len(mons[0]) == 0 {
		return "", errors.New("論理モニタにモニタがありません")
	}
	c, _ := mons[0][0].(string)
	if c == "" {
		return "", errors.New("connector 名が空です")
	}
	return c, nil
}

// PointerExtent は、connector のモニタへの NotifyPointerMotionAbsolute の座標の範囲（幅・高さ）を返す。
// モニタの現在のモードの大きさ（物理ピクセル）で、論理モニタが 90 度・270 度回転していれば幅と高さを入れ替える。
//
// Mutter はストリームへの絶対座標を、論理レイアウト（GNOME の既定）ではモニタの拡大率で割ってから論理座標にし、
// 物理レイアウトではそのまま使う（mutter の meta_screen_cast_monitor_stream_transform_position）。
// どちらでも「論理モニタの大きさ × 拡大率」＝「モードの大きさ」が範囲になるので、レイアウトの方式にも、
// ストリーム（映像）の大きさが論理ピクセルか物理ピクセルかにも依存しない（2026-12-14 決定）。
func PointerExtent(body []any, connector string) (w, h float64, err error) {
	if len(body) < 3 {
		return 0, 0, errors.New("GetCurrentState の応答が短すぎます")
	}
	mons, _ := body[1].([][]any)
	found := false
	for _, m := range mons {
		if len(m) < 2 {
			continue
		}
		spec, _ := m[0].([]any)
		if len(spec) == 0 || spec[0] != connector {
			continue
		}
		found = true
		modes, _ := m[1].([][]any)
		for _, md := range modes {
			if len(md) < 7 {
				continue
			}
			props, _ := md[6].(map[string]dbus.Variant)
			cur, _ := props["is-current"].Value().(bool)
			if !cur {
				continue
			}
			mw, ok1 := md[1].(int32)
			mh, ok2 := md[2].(int32)
			if !ok1 || !ok2 || mw <= 0 || mh <= 0 {
				return 0, 0, fmt.Errorf("%s の現在のモードの大きさが不正です", connector)
			}
			w, h = float64(mw), float64(mh)
			if t := transformOf(body, connector); t%2 == 1 { // 1・3（90°・270°）と 5・7（反転つき）
				w, h = h, w
			}
			return w, h, nil
		}
	}
	if !found {
		return 0, 0, fmt.Errorf("モニタ %q が見つかりません", connector)
	}
	return 0, 0, fmt.Errorf("モニタ %q の現在のモードが見つかりません", connector)
}

// transformOf は connector を含む論理モニタの transform（0〜7）を返す。見つからなければ 0。
func transformOf(body []any, connector string) uint32 {
	lms, _ := body[2].([][]any)
	for _, lm := range lms {
		if len(lm) < 6 {
			continue
		}
		mons, _ := lm[5].([][]any)
		for _, m := range mons {
			if len(m) > 0 && m[0] == connector {
				t, _ := lm[3].(uint32)
				return t
			}
		}
	}
	return 0
}

func sizeOf(v dbus.Variant) (int, int) {
	s, ok := v.Value().([]any)
	if !ok || len(s) != 2 {
		return 0, 0
	}
	w, _ := s[0].(int32)
	h, _ := s[1].(int32)
	return int(w), int(h)
}

type session struct {
	conn   *dbus.Conn
	log    *slog.Logger
	rd     dbus.BusObject
	rdPath dbus.ObjectPath
	stPath dbus.ObjectPath
	stream backend.Stream

	started   bool
	clipboard bool

	mu       sync.Mutex
	clipText string        // 自分がクリップボードの持ち主のときに渡す内容
	owner    bool          // 自分がクリップボードの持ち主か
	served   chan struct{} // clipText が渡されたら閉じる
	servedOK bool

	stopping  atomic.Bool // 自分で止めている（このあと届く Closed は外からの停止ではない）
	closeOnce sync.Once
	done      chan struct{}
}

func (s *session) Stream() backend.Stream { return s.stream }
func (s *session) Done() <-chan struct{}  { return s.done }

func (s *session) call(method string, args ...any) error {
	return s.rd.Call(rdSession+"."+method, 0, args...).Err
}

func (s *session) MotionAbs(x, y float64) error {
	// 移動は頻度が高いので応答を待たない（同じ接続上の順序は保たれる）
	return s.rd.Call(rdSession+".NotifyPointerMotionAbsolute", dbus.FlagNoReplyExpected, string(s.stPath), x, y).Err
}

func (s *session) Button(button int32, down bool) error {
	return s.call("NotifyPointerButton", button, down)
}

func (s *session) AxisDiscrete(axis backend.Axis, steps int32) error {
	return s.call("NotifyPointerAxisDiscrete", uint32(axis), steps)
}

func (s *session) AxisSmooth(dx, dy float64) error {
	return s.call("NotifyPointerAxis", dx, dy, uint32(axisSourceContinuous))
}

func (s *session) Key(keycode uint32, down bool) error {
	return s.call("NotifyKeyboardKeycode", keycode, down)
}

func (s *session) SetClipboardText(text string) (<-chan struct{}, error) {
	if !s.clipboard {
		return nil, errors.New("クリップボードが有効になっていません")
	}
	served := make(chan struct{})
	s.mu.Lock()
	s.clipText = text
	s.served, s.servedOK = served, false
	s.mu.Unlock()
	if err := s.call("SetSelection", map[string]dbus.Variant{
		"mime-types": dbus.MakeVariant(ClipboardMimeTypes),
	}); err != nil {
		return nil, fmt.Errorf("SetSelection: %w", err)
	}
	s.mu.Lock()
	s.owner = true
	s.mu.Unlock()
	return served, nil
}

func (s *session) ClearClipboard(wait time.Duration) (bool, error) {
	s.mu.Lock()
	need := s.clipboard && s.owner && s.clipText != ""
	s.mu.Unlock()
	if !need {
		return false, nil
	}
	served, err := s.SetClipboardText("")
	if err != nil {
		return false, err
	}
	// GNOME のクリップボードの保存の仕組みが、新しい（空の）内容を読み取るまで待つ。読まれなければ、そのまま進める
	select {
	case <-served:
	case <-time.After(wait):
	}
	return true, nil
}

// dispatch は Mutter からのシグナルを処理する。
func (s *session) dispatch(sig chan *dbus.Signal) {
	for v := range sig {
		switch {
		case v.Path == s.rdPath && v.Name == rdSession+".Closed":
			if s.stopping.Load() {
				continue
			}
			s.log.Warn("Mutter がセッションを閉じました（上部バーの停止ボタン、モニタの構成の変化など）")
			s.markDone()
		case v.Path == s.rdPath && v.Name == rdSession+".SelectionOwnerChanged" && len(v.Body) == 1:
			opts, _ := v.Body[0].(map[string]dbus.Variant)
			own := false
			if b, ok := opts["session-is-owner"]; ok {
				own, _ = b.Value().(bool)
			}
			s.mu.Lock()
			s.owner = own
			s.mu.Unlock()
		case v.Path == s.rdPath && v.Name == rdSession+".SelectionTransfer" && len(v.Body) == 2:
			mime, _ := v.Body[0].(string)
			serial, _ := v.Body[1].(uint32)
			go s.transfer(mime, serial)
		}
	}
}

// transfer は、貼り付け先のアプリが求めたクリップボードの内容を書き込む。
func (s *session) transfer(mime string, serial uint32) {
	s.mu.Lock()
	text, owner, served := s.clipText, s.owner, s.served
	s.mu.Unlock()
	known := false
	for _, m := range ClipboardMimeTypes {
		known = known || m == mime
	}
	if !owner || !known {
		_ = s.call("SelectionWriteDone", serial, false)
		return
	}
	var fd dbus.UnixFD
	if err := s.rd.Call(rdSession+".SelectionWrite", 0, serial).Store(&fd); err != nil {
		s.log.Warn("クリップボードの書き込み口を開けません", "err", err)
		_ = s.call("SelectionWriteDone", serial, false)
		return
	}
	f := os.NewFile(uintptr(fd), "selection")
	_, werr := f.Write([]byte(text))
	cerr := f.Close()
	ok := werr == nil && cerr == nil
	if !ok {
		s.log.Warn("クリップボードの内容を書き込めません", "err", errors.Join(werr, cerr))
	}
	if err := s.call("SelectionWriteDone", serial, ok); err != nil {
		s.log.Warn("SelectionWriteDone に失敗", "err", err)
	}
	if ok {
		s.mu.Lock()
		if s.served == served && !s.servedOK {
			s.servedOK = true
			close(served)
		}
		s.mu.Unlock()
	}
	s.log.Debug("クリップボードの内容を渡しました", "mime", mime, "bytes", len(text))
}

func (s *session) markDone() {
	s.closeOnce.Do(func() { close(s.done) })
}

// Close はセッションを止める。Done は閉じない（Done は外から閉じられたときだけ閉じる）。
func (s *session) Close() error {
	if !s.stopping.CompareAndSwap(false, true) {
		return nil
	}
	var err error
	if s.started {
		err = s.call("Stop")
	}
	if cerr := s.conn.Close(); err == nil {
		err = cerr
	}
	return err
}
