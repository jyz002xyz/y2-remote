// Package backend は、画面の取得と入力の注入を行う「バックエンド」の共通の型を定める。
//
// フェーズ2a の実装は Mutter の API を直接使うもの（backend/mutter）だけ。
// 将来 GNOME で Mutter の API が制限されたときに、ポータル（xdg-desktop-portal）のバックエンドを
// 同じインターフェースで追加できるようにしておく（docs/ARCHITECTURE.md）。
package backend

import (
	"context"
	"os"
	"time"
)

// Stream は取得中の画面（PipeWire のノード）。
type Stream struct {
	Node   uint32 // PipeWire のノード ID
	Width  int    // 映像の幅（Mutter の Stream.Parameters の size。エンコーダの入力の大きさに使う）
	Height int    // 同じく高さ
	// PointerWidth・PointerHeight は MotionAbs の座標の範囲（正規化座標 1.0 に当たる値）。Mutter ではモニタの
	// 現在のモードの大きさ（物理ピクセル。回転していれば入れ替え）。映像の大きさとは異なりうる
	// （2026-12-14 の実測：拡大率 1.667 の 2560×1600 のパネルで、映像は 1536×960、範囲は 2560×1600）
	PointerWidth, PointerHeight float64
	Remote                      *os.File // PipeWire への接続（ポータルの OpenPipeWireRemote の fd）。nil なら既定の接続を使う
	Name                        string   // 表示用（モニタの connector 名など）
	Virtual                     bool     // 仮想モニタ（RecordVirtual）を取得している
	// CursorMetadata は、カーソルを映像に描き込まず、PipeWire のバッファのメタデータで渡すストリーム
	// （Mutter の cursor-mode=metadata）。このときは y2-capture で読む（pipewiresrc はカーソルの形を捨てる）
	CursorMetadata bool
}

// Axis はホイールの軸。
type Axis uint32

const (
	AxisVertical   Axis = 0
	AxisHorizontal Axis = 1
)

// Session は 1 つの画面取得・入力注入のセッション。メソッドは並行に呼んでよい。
type Session interface {
	// Stream は取得中の画面を返す。
	Stream() Stream
	// MotionAbs はポインタを、ストリームの座標系の (x, y) へ移動する。
	MotionAbs(x, y float64) error
	// Button はマウスのボタン（evdev の BTN_*）を押下・解放する。
	Button(button int32, down bool) error
	// AxisDiscrete はホイールをノッチ単位で回す（正は下・右）。
	AxisDiscrete(axis Axis, steps int32) error
	// AxisSmooth はホイールを連続量で回す。1 ノッチ = 10（Mutter の単位）。
	AxisSmooth(dx, dy float64) error
	// Key はキー（evdev の KEY_*）を押下・解放する。
	Key(keycode uint32, down bool) error
	// SetClipboardText はクリップボードの内容を text にする（貼り付けは呼び出し側がキーで行う）。
	// 戻り値のチャネルは、この内容がどこかのアプリに 1 回以上渡されたときに閉じる。
	SetClipboardText(text string) (served <-chan struct{}, err error)
	// ClearClipboard は、このセッションが書き込んだクリップボードの内容がまだ使われている（このセッションが持ち主のまま）
	// なら、空の内容で上書きし、どこかに渡されるまで wait だけ待つ（GNOME はクリップボードの持ち主がいなくなっても
	// 最後の内容を保つので、そのままにすると切断の後も残る）。上書きしたら true を返す。
	ClearClipboard(wait time.Duration) (cleared bool, err error)
	// Done は、セッションが外から閉じられたとき（上部バーの停止、モニタの構成の変化など）に閉じる。
	Done() <-chan struct{}
	// Close はセッションを止める。何度呼んでもよい。
	Close() error
}

// Opener はセッションを作る。
type Opener interface {
	Name() string
	Open(ctx context.Context) (Session, error)
}
