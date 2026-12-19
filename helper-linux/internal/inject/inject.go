// Package inject は IPC の入力（MOTION・BUTTON・WHEEL・KEY・TEXT・release_all）をバックエンドの操作に変換する。
// 注入して未解放のキーとボタンを自分で追跡し、release_all と IPC の切断のときにすべて解放する（docs/IPC.md 6 章）。
package inject

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/keymap"
)

// マウスのボタン（linux/input-event-codes.h の BTN_*）。IPC の buttons のビット順（W3C の PointerEvent.buttons）に並べる。
var buttonCodes = [5]int32{
	0x110, // bit0 左（BTN_LEFT）
	0x111, // bit1 右（BTN_RIGHT）
	0x112, // bit2 中（BTN_MIDDLE）
	0x113, // bit3 戻る（BTN_SIDE）
	0x114, // bit4 進む（BTN_EXTRA）
}

var buttonNames = [5]string{"left", "right", "middle", "back", "forward"}

// wheelNotch は IPC のホイールの 1 ノッチ。smoothPerNotch は Mutter の NotifyPointerAxis での 1 ノッチ。
const (
	wheelNotch     = 120
	smoothPerNotch = 10.0
)

// ServeWait は、確定文字列の貼り付けの後、貼り付け先がクリップボードの内容を受け取るまで待つ上限。
// 受け取りを待つのは、続くキー（Enter など）が貼り付けより先に処理されないようにするためと、
// 次の TEXT でクリップボードの内容を上書きしてしまわないようにするため。
var ServeWait = 500 * time.Millisecond

// PasteKeys は "ctrl+v" のような書式の貼り付けキーを evdev のキーコードの列にする。
func PasteKeys(spec string) ([]uint32, error) {
	alias := map[string]string{
		"ctrl": "ControlLeft", "control": "ControlLeft", "shift": "ShiftLeft",
		"alt": "AltLeft", "super": "MetaLeft", "meta": "MetaLeft", "insert": "Insert",
	}
	var out []uint32
	for _, p := range strings.Split(strings.ToLower(spec), "+") {
		code, ok := alias[p]
		if !ok && len(p) == 1 && p[0] >= 'a' && p[0] <= 'z' {
			code, ok = "Key"+strings.ToUpper(p), true
		}
		if !ok {
			return nil, fmt.Errorf("貼り付けキーの指定 %q を解釈できません（例：ctrl+v、ctrl+shift+v、shift+insert）", spec)
		}
		k, _ := keymap.Evdev(code)
		out = append(out, k)
	}
	if len(out) == 0 {
		return nil, errors.New("貼り付けキーが空です")
	}
	return out, nil
}

// ToStream は正規化座標（0〜1）を、範囲 w×h（backend.Stream の PointerWidth・PointerHeight）の座標に変換する。
// 範囲外は端に寄せる（右端・下端は w-1・h-1）。
func ToStream(x, y float32, w, h float64) (float64, float64) {
	clamp := func(v float32, size float64) float64 {
		f := float64(v) * size
		if math.IsNaN(f) || f < 0 {
			return 0
		}
		return math.Min(f, size-1)
	}
	return clamp(x, w), clamp(y, h)
}

// Injector は 1 つのセッションへの注入を受け持つ。メソッドは IPC の受信ゴルーチンから順に呼ぶ。
type Injector struct {
	s     backend.Session
	log   *slog.Logger
	paste []uint32
	// commit が非 nil なら、確定文字列はこれで入力する（IBus のエンジン。クリップボードは使わない）。
	// nil なら、予備の方法（クリップボードと貼り付けキー）で入力する
	commit TextCommitter

	mu      sync.Mutex
	keys    map[uint32]string // 押下中のキー（evdev → code）
	buttons uint8             // 押下中のボタン（IPC のビット）
}

// TextCommitter は確定文字列を入力する方法（IBus のエンジン、ibus.Committer）。
type TextCommitter interface {
	CommitText(text string) error
}

// CommitSettle は、確定文字列を渡した後に待つ時間。続くキー（Enter など）が、確定文字列より先に
// アプリへ届かないようにする（確定文字列は IBus、キーは Mutter と、経路が異なるため）。
var CommitSettle = 30 * time.Millisecond

// New は Injector を作る。paste は予備の方法（クリップボード）で確定文字列の貼り付けに使うキー（PasteKeys の結果）。
func New(s backend.Session, log *slog.Logger, paste []uint32) *Injector {
	return &Injector{s: s, log: log, paste: paste, keys: map[uint32]string{}}
}

// SetTextCommitter は確定文字列の入力に c（IBus）を使うようにする。nil なら予備の方法（クリップボード）に戻す。
func (in *Injector) SetTextCommitter(c TextCommitter) {
	in.mu.Lock()
	in.commit = c
	in.mu.Unlock()
}

// ClipboardClearWait は、クリップボードを空にしたとき、空の内容が読み取られるのを待つ長さ。
var ClipboardClearWait = 500 * time.Millisecond

// ClearClipboard は、確定文字列のためにクリップボードへ書いた内容がまだ使われていれば、空の内容で上書きする
// （切断のときと、IBus 方式に戻したときに使う。GNOME は持ち主がいなくなっても最後の内容を保つため）。上書きしたら true。
func (in *Injector) ClearClipboard() (bool, error) {
	return in.s.ClearClipboard(ClipboardClearWait)
}

func (in *Injector) move(x, y float32) error {
	st := in.s.Stream()
	sx, sy := ToStream(x, y, st.PointerWidth, st.PointerHeight)
	return in.s.MotionAbs(sx, sy)
}

// Motion はポインタを移動する。
func (in *Injector) Motion(x, y float32) error { return in.move(x, y) }

// Button は (x, y) へ移動してから、前回との差分でボタンを押下・解放する。
func (in *Injector) Button(x, y float32, buttons uint8) error {
	if err := in.move(x, y); err != nil {
		return err
	}
	in.mu.Lock()
	prev := in.buttons
	in.mu.Unlock()
	var errs []error
	for i, code := range buttonCodes {
		bit := uint8(1) << i
		if prev&bit == buttons&bit {
			continue
		}
		down := buttons&bit != 0
		if err := in.s.Button(code, down); err != nil {
			errs = append(errs, err)
			continue
		}
		in.mu.Lock()
		if down {
			in.buttons |= bit
		} else {
			in.buttons &^= bit
		}
		in.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Wheel は (x, y) へ移動してからホイールを回す。120 の倍数はノッチ単位、それ以外は連続量で送る。
func (in *Injector) Wheel(x, y float32, dx, dy int16) error {
	if err := in.move(x, y); err != nil {
		return err
	}
	var sdx, sdy float64
	var errs []error
	for _, a := range []struct {
		v    int16
		axis backend.Axis
		s    *float64
	}{{dy, backend.AxisVertical, &sdy}, {dx, backend.AxisHorizontal, &sdx}} {
		switch {
		case a.v == 0:
		case a.v%wheelNotch == 0:
			errs = append(errs, in.s.AxisDiscrete(a.axis, int32(a.v/wheelNotch)))
		default:
			*a.s = float64(a.v) * smoothPerNotch / wheelNotch
		}
	}
	if sdx != 0 || sdy != 0 {
		errs = append(errs, in.s.AxisSmooth(sdx, sdy))
	}
	return errors.Join(errs...)
}

// Key は code のキーを押下・解放する。表にない code は無視する（ログのみ）。
// 押下中のキーへの重複した押下（クライアントのキーリピート）は捨てる。リピートはコンポジタが自分で行うため。
// 押下していないキーへの解放も捨てる。
func (in *Injector) Key(code string, down bool) error {
	k, ok := keymap.Evdev(code)
	if !ok {
		in.log.Warn("変換表にないキーです。無視します", "code", code)
		return nil
	}
	in.mu.Lock()
	_, held := in.keys[k]
	in.mu.Unlock()
	if down == held {
		in.log.Debug("押下状態が変わらないキーを捨てました", "code", keymap.LogName(code), "down", down)
		return nil
	}
	if err := in.s.Key(k, down); err != nil {
		return err
	}
	in.mu.Lock()
	if down {
		in.keys[k] = code
	} else {
		delete(in.keys, k)
	}
	in.mu.Unlock()
	return nil
}

// Text は確定文字列を入力する。IBus のエンジンがあればそれで渡し（クリップボードは使わない）、
// なければ予備の方法（クリップボード経由の貼り付け）を使う。
func (in *Injector) Text(text string) error {
	in.mu.Lock()
	c := in.commit
	in.mu.Unlock()
	if c != nil {
		if err := c.CommitText(text); err != nil {
			return fmt.Errorf("IBus で確定文字列を渡せません: %w", err)
		}
		time.Sleep(CommitSettle)
		return nil
	}
	return in.pasteText(text)
}

// pasteText は確定文字列を、クリップボード経由の貼り付けで入力する。クリップボードの元の内容は上書きされる。
// 貼り付けキーのうち、利用者が押下中のもの（例：Ctrl を押しながら）は押下・解放しない。
func (in *Injector) pasteText(text string) error {
	served, err := in.s.SetClipboardText(text)
	if err != nil {
		return err
	}
	in.mu.Lock()
	var press []uint32
	for _, k := range in.paste {
		if _, held := in.keys[k]; !held {
			press = append(press, k)
		}
	}
	in.mu.Unlock()
	var errs []error
	for _, k := range press {
		errs = append(errs, in.s.Key(k, true))
	}
	for _, k := range slices.Backward(press) {
		errs = append(errs, in.s.Key(k, false))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	select {
	case <-served:
	case <-time.After(ServeWait):
		in.log.Warn("貼り付け先がクリップボードの内容を受け取りませんでした（貼り付けに対応しない場所の可能性）", "wait", ServeWait)
	}
	return nil
}

// ReleaseAll は押下中のキーとボタンをすべて解放し、その内容を返す（例 "keys=[ShiftLeft] buttons=[left]"）。
func (in *Injector) ReleaseAll() string {
	in.mu.Lock()
	keys := make([]uint32, 0, len(in.keys))
	names := make([]string, 0, len(in.keys))
	for k, c := range in.keys {
		keys = append(keys, k)
		names = append(names, keymap.LogName(c))
	}
	buttons := in.buttons
	in.mu.Unlock()
	slices.Sort(keys)
	slices.Sort(names)
	for _, k := range keys {
		if err := in.s.Key(k, false); err != nil {
			in.log.Warn("キーの解放に失敗", "keycode", k, "err", err)
		}
	}
	var bnames []string
	for i, code := range buttonCodes {
		if buttons&(1<<i) != 0 {
			bnames = append(bnames, buttonNames[i])
			if err := in.s.Button(code, false); err != nil {
				in.log.Warn("ボタンの解放に失敗", "button", buttonNames[i], "err", err)
			}
		}
	}
	in.mu.Lock()
	clear(in.keys)
	in.buttons = 0
	in.mu.Unlock()
	return fmt.Sprintf("keys=[%s] buttons=[%s]", strings.Join(names, ","), strings.Join(bnames, ","))
}
