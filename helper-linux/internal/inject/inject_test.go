package inject

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
)

// fake は呼ばれた操作を文字列で記録するバックエンド。
type fake struct {
	mu      sync.Mutex
	calls   []string
	serve   bool // SetClipboardText の内容をすぐ「渡した」ことにする
	clip    string
	failKey bool
	stream  *backend.Stream
}

func (f *fake) rec(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

func (f *fake) take() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.calls
	f.calls = nil
	return c
}

func (f *fake) Stream() backend.Stream {
	if f.stream != nil {
		return *f.stream
	}
	return backend.Stream{Width: 1536, Height: 960, PointerWidth: 1536, PointerHeight: 960}
}
func (f *fake) MotionAbs(x, y float64) error {
	f.rec(fmt.Sprintf("move %.1f,%.1f", x, y))
	return nil
}
func (f *fake) Button(b int32, down bool) error {
	f.rec(fmt.Sprintf("button %#x %v", b, down))
	return nil
}
func (f *fake) AxisDiscrete(a backend.Axis, steps int32) error {
	f.rec(fmt.Sprintf("discrete %d %d", a, steps))
	return nil
}
func (f *fake) AxisSmooth(dx, dy float64) error {
	f.rec(fmt.Sprintf("smooth %.2f,%.2f", dx, dy))
	return nil
}
func (f *fake) Key(k uint32, down bool) error {
	if f.failKey {
		return fmt.Errorf("失敗")
	}
	f.rec(fmt.Sprintf("key %d %v", k, down))
	return nil
}
func (f *fake) SetClipboardText(t string) (<-chan struct{}, error) {
	f.rec("clip " + t)
	f.clip = t
	ch := make(chan struct{})
	if f.serve {
		close(ch)
	}
	return ch, nil
}
func (f *fake) ClearClipboard(time.Duration) (bool, error) {
	if f.clip == "" {
		return false, nil
	}
	f.rec("clear")
	f.clip = ""
	return true, nil
}
func (f *fake) Done() <-chan struct{} { return nil }
func (f *fake) Close() error          { return nil }

func newInj(t *testing.T) (*Injector, *fake) {
	t.Helper()
	f := &fake{serve: true}
	paste, err := PasteKeys("ctrl+v")
	if err != nil {
		t.Fatal(err)
	}
	return New(f, slog.New(slog.NewTextHandler(io.Discard, nil)), paste), f
}

func eq(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got %q\nwant %q", got, want)
	}
}

func TestToStream(t *testing.T) {
	cases := []struct {
		x, y   float32
		wx, wy float64
	}{
		{0, 0, 0, 0},
		{0.5, 0.5, 768, 480},
		{1, 1, 1535, 959}, // 右下の端はモニタの内側に寄せる
		{-0.1, 2, 0, 959},
		{float32(math.NaN()), 0.25, 0, 240},
	}
	for _, c := range cases {
		x, y := ToStream(c.x, c.y, 1536, 960)
		if x != c.wx || y != c.wy {
			t.Errorf("(%v,%v): got (%v,%v) want (%v,%v)", c.x, c.y, x, y, c.wx, c.wy)
		}
	}
}

// 映像（1536×960、論理ピクセル）とポインタの範囲（2560×1600、モードの大きさ）が異なるとき、範囲のほうを使う
func TestPointerUsesModeSize(t *testing.T) {
	f := &fake{stream: &backend.Stream{Width: 1536, Height: 960, PointerWidth: 2560, PointerHeight: 1600}}
	in := New(f, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err := in.Motion(0.3, 0.4); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 768.0,640.0"})
	if err := in.Motion(1, 1); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 2559.0,1599.0"})
	// 回転（PointerExtent が幅と高さを入れ替えたもの）
	f.stream = &backend.Stream{Width: 960, Height: 1536, PointerWidth: 1600, PointerHeight: 2560}
	if err := in.Motion(0.5, 0.25); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 800.0,640.0"})
}

func TestButtonDiff(t *testing.T) {
	in, f := newInj(t)
	if err := in.Button(0.5, 0.5, 1); err != nil { // 左を押す
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"move 768.0,480.0", "button 0x110 true"})
	_ = in.Button(0.5, 0.5, 1|2) // 右も押す（左は変わらない）
	eq(t, f.take(), []string{"move 768.0,480.0", "button 0x111 true"})
	_ = in.Button(0.25, 0.5, 2) // 左を離す
	eq(t, f.take(), []string{"move 384.0,480.0", "button 0x110 false"})
	_ = in.Button(0.25, 0.5, 2|8|16) // 戻る・進む
	eq(t, f.take(), []string{"move 384.0,480.0", "button 0x113 true", "button 0x114 true"})
}

func TestWheel(t *testing.T) {
	in, f := newInj(t)
	_ = in.Wheel(0, 0, 0, 240)
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 0 2"})
	_ = in.Wheel(0, 0, -120, 0)
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 1 -1"})
	_ = in.Wheel(0, 0, 30, -60) // トラックパッドなどの細かい量
	eq(t, f.take(), []string{"move 0.0,0.0", "smooth 2.50,-5.00"})
	_ = in.Wheel(0, 0, 30, 120) // 縦はノッチ、横は連続量
	eq(t, f.take(), []string{"move 0.0,0.0", "discrete 0 1", "smooth 2.50,0.00"})
}

func TestKeyDedupAndUnknown(t *testing.T) {
	in, f := newInj(t)
	_ = in.Key("ShiftLeft", true)
	_ = in.Key("KeyA", true)
	_ = in.Key("KeyA", true) // クライアントのキーリピート → 捨てる
	_ = in.Key("KeyA", false)
	_ = in.Key("KeyA", false) // 押下していないキーの解放 → 捨てる
	_ = in.Key("Unidentified", true)
	_ = in.Key("ShiftLeft", false)
	eq(t, f.take(), []string{"key 42 true", "key 30 true", "key 30 false", "key 42 false"})
}

func TestKeyErrorDoesNotTrack(t *testing.T) {
	in, f := newInj(t)
	f.failKey = true
	if err := in.Key("KeyA", true); err == nil {
		t.Fatal("エラーになるはず")
	}
	f.failKey = false
	if got := in.ReleaseAll(); got != "keys=[] buttons=[]" {
		t.Fatalf("失敗した押下は追跡しないはず: %s", got)
	}
}

func TestReleaseAll(t *testing.T) {
	in, f := newInj(t)
	_ = in.Key("ShiftLeft", true)
	_ = in.Key("KeyB", true)
	_ = in.Button(0, 0, 1|4)
	f.take()
	got := in.ReleaseAll()
	if got != "keys=[ShiftLeft,（文字のキー）] buttons=[left,middle]" { // 文字のキーは伏せる（パスワードがログに残らないように）
		t.Fatalf("解放内容: %s", got)
	}
	eq(t, f.take(), []string{"key 42 false", "key 48 false", "button 0x110 false", "button 0x112 false"})
	if got := in.ReleaseAll(); got != "keys=[] buttons=[]" {
		t.Fatalf("2 回目は空のはず: %s", got)
	}
	if c := f.take(); len(c) != 0 {
		t.Fatalf("2 回目は何も注入しないはず: %q", c)
	}
	// 解放の後は、同じキーを再び押下できる
	_ = in.Key("KeyB", true)
	eq(t, f.take(), []string{"key 48 true"})
}

func TestTextPaste(t *testing.T) {
	in, f := newInj(t)
	if err := in.Text("日本語"); err != nil {
		t.Fatal(err)
	}
	eq(t, f.take(), []string{"clip 日本語", "key 29 true", "key 47 true", "key 47 false", "key 29 false"})

	// Ctrl を押下中なら、Ctrl は押下・解放しない（利用者の Ctrl を離してしまわない）
	_ = in.Key("ControlLeft", true)
	f.take()
	_ = in.Text("a")
	eq(t, f.take(), []string{"clip a", "key 47 true", "key 47 false"})
	if got := in.ReleaseAll(); got != "keys=[ControlLeft] buttons=[]" {
		t.Fatalf("Ctrl は押下中のまま: %s", got)
	}
}

func TestTextWaitsForServe(t *testing.T) {
	in, f := newInj(t)
	f.serve = false
	old := ServeWait
	ServeWait = 50 * time.Millisecond
	defer func() { ServeWait = old }()
	start := time.Now()
	if err := in.Text("x"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 50*time.Millisecond {
		t.Fatalf("受け取りを待たずに戻った: %v", d)
	}
}

func TestPasteKeys(t *testing.T) {
	cases := map[string][]uint32{
		"ctrl+v":       {29, 47},
		"Ctrl+Shift+V": {29, 42, 47},
		"shift+insert": {42, 110},
	}
	for spec, want := range cases {
		got, err := PasteKeys(spec)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v want %v", spec, got, err, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "hyper+v", "ctrl+vv"} {
		if _, err := PasteKeys(bad); err == nil {
			t.Errorf("%q はエラーになるはず", bad)
		}
	}
}

type fakeCommitter struct {
	texts []string
	err   error
}

func (c *fakeCommitter) CommitText(t string) error {
	if c.err != nil {
		return c.err
	}
	c.texts = append(c.texts, t)
	return nil
}

// IBus があれば、クリップボードも貼り付けキーも使わない
func TestTextUsesCommitter(t *testing.T) {
	in, f := newInj(t)
	c := &fakeCommitter{}
	in.SetTextCommitter(c)
	if err := in.Text("日本語"); err != nil {
		t.Fatal(err)
	}
	if len(c.texts) != 1 || c.texts[0] != "日本語" {
		t.Fatalf("committer: %v", c.texts)
	}
	eq(t, f.take(), nil)
	if f.clip != "" {
		t.Fatalf("クリップボードに触れた: %q", f.clip)
	}
	// IBus が失敗しても、クリップボードには切り替えない（エラーを返す）
	c.err = errors.New("no focus")
	if err := in.Text("x"); err == nil {
		t.Fatal("エラーを返すはず")
	}
	eq(t, f.take(), nil)
	// nil に戻すと予備の方法（クリップボード）
	in.SetTextCommitter(nil)
	f.serve = true
	if err := in.Text("予備"); err != nil {
		t.Fatal(err)
	}
	if f.clip != "予備" {
		t.Fatalf("予備の方法: %q", f.clip)
	}
}
