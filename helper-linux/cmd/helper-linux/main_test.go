package main

import (
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/ibus"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/inject"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fakeSession は画面共有のセッションの偽物（クリップボードへの書き込みだけを記録する）。
type fakeSession struct {
	mu   sync.Mutex
	clip []string
}

func (f *fakeSession) Stream() backend.Stream {
	return backend.Stream{Width: 1536, Height: 960, PointerWidth: 2560, PointerHeight: 1600}
}
func (f *fakeSession) MotionAbs(x, y float64) error           { return nil }
func (f *fakeSession) Button(int32, bool) error               { return nil }
func (f *fakeSession) AxisDiscrete(backend.Axis, int32) error { return nil }
func (f *fakeSession) AxisSmooth(dx, dy float64) error        { return nil }
func (f *fakeSession) Key(uint32, bool) error                 { return nil }
func (f *fakeSession) Done() <-chan struct{}                  { return nil }
func (f *fakeSession) Close() error                           { return nil }
func (f *fakeSession) ClearClipboard(time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.clip) == 0 || f.clip[len(f.clip)-1] == "" {
		return false, nil
	}
	f.clip = append(f.clip, "")
	return true, nil
}
func (f *fakeSession) SetClipboardText(t string) (<-chan struct{}, error) {
	f.mu.Lock()
	f.clip = append(f.clip, t)
	f.mu.Unlock()
	ch := make(chan struct{})
	close(ch)
	return ch, nil
}

// fakeReg は IBus のエンジンを登録した接続の偽物（確定文字列を記録する）。
type fakeReg struct {
	global  string
	commits []string
}

func (r *fakeReg) GlobalEngine() (string, error)  { return r.global, nil }
func (r *fakeReg) SetGlobalEngine(n string) error { r.global = n; return nil }
func (r *fakeReg) WaitFocus(time.Duration) bool   { return true }
func (r *fakeReg) Focused() bool                  { return true }
func (r *fakeReg) Commit(t string) error          { r.commits = append(r.commits, t); return nil }
func (r *fakeReg) Alive() bool                    { return true }
func (r *fakeReg) Close() error                   { return nil }

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func newTestHelper(t *testing.T, textMethod string, reg *fakeReg, connErr error) *helper {
	h := &helper{log: discard, paste: []uint32{29, 47}, textMethod: textMethod}
	if textMethod != "clipboard" {
		h.keeper = &ibus.Keeper{
			Connect: func(func(string)) (ibus.Registered, error) {
				if connErr != nil {
					return nil, connErr
				}
				return reg, nil
			},
			Dial:  func() (ibus.Plain, error) { return nil, errors.New("使わない") },
			State: filepath.Join(t.TempDir(), "ibus-engine-before"),
			Log:   discard, EnsureTries: 1, EnsureInterval: time.Millisecond,
		}
	}
	return h
}

func newTestCapture(h *helper, s *fakeSession) *capture {
	cp := &capture{in: inject.New(s, discard, h.paste)}
	h.setupText(cp)
	return cp
}

// 既定は IBus 方式。切り替えるとクリップボード方式になり、戻すと IBus 方式に戻る
func TestTextMethodSwitch(t *testing.T) {
	reg := &fakeReg{global: "xkb:jp::jpn"}
	h := newTestHelper(t, "auto", reg, nil)
	s := &fakeSession{}
	cp := newTestCapture(h, s)
	if cp.method != ipc.TextMethodIBus || !slices.Equal(cp.methods, []string{ipc.TextMethodIBus, ipc.TextMethodClipboard}) {
		t.Fatalf("既定 %s %v", cp.method, cp.methods)
	}
	if reg.global != ibus.EngineName {
		t.Fatalf("エンジンが切り替わっていない: %s", reg.global)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(cp.in.Text("一"))
	h.setTextMethod(cp, ipc.TextMethodClipboard)
	must(cp.in.Text("二"))
	h.setTextMethod(cp, ipc.TextMethodIBus)
	must(cp.in.Text("三"))
	// IBus 方式に戻したとき、確定文字列のために書いたクリップボードを空にする
	if !slices.Equal(reg.commits, []string{"一", "三"}) || !slices.Equal(s.clip, []string{"二", ""}) {
		t.Fatalf("IBus %v クリップボード %v", reg.commits, s.clip)
	}
	// 未知・使えない方法は無視する
	h.setTextMethod(cp, "xim")
	if cp.method != ipc.TextMethodIBus {
		t.Fatal(cp.method)
	}
	// 終了で元に戻る（接続は閉じない）
	if err := h.keeper.Stop(); err != nil || reg.global != "xkb:jp::jpn" {
		t.Fatalf("%v %s", err, reg.global)
	}
}

// 画面共有を止めるとき、確定文字列のために書いたクリップボードを空にする（書いていなければ何もしない）
func TestStopCaptureClearsClipboard(t *testing.T) {
	for _, wrote := range []bool{false, true} {
		h := newTestHelper(t, "clipboard", nil, nil)
		s := &fakeSession{}
		cp := newTestCapture(h, s)
		if wrote {
			if err := cp.in.Text("秘密"); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan struct{})
		close(done)
		cp.cancel, cp.encDone, cp.sess = func() {}, done, s
		h.stopCapture(cp, "試験の")
		want := []string{}
		if wrote {
			want = []string{"秘密", ""}
		}
		if !slices.Equal(s.clip, want) && !(len(want) == 0 && len(s.clip) == 0) {
			t.Fatalf("書いた %v: クリップボード %q", wrote, s.clip)
		}
	}
}

// IBus が使えない環境では、クリップボード方式だけ（IBus 方式は求められても選ばない）
func TestTextMethodIBusUnavailable(t *testing.T) {
	h := newTestHelper(t, "auto", nil, errors.New("IBus がない"))
	s := &fakeSession{}
	cp := newTestCapture(h, s)
	if cp.method != ipc.TextMethodClipboard || !slices.Equal(cp.methods, []string{ipc.TextMethodClipboard}) {
		t.Fatalf("%s %v", cp.method, cp.methods)
	}
	h.setTextMethod(cp, ipc.TextMethodIBus)
	if cp.method != ipc.TextMethodClipboard {
		t.Fatal(cp.method)
	}
	if err := cp.in.Text("あ"); err != nil || !slices.Equal(s.clip, []string{"あ"}) {
		t.Fatalf("%v %v", err, s.clip)
	}
	if err := (&ipc.Control{Kind: ipc.CtrlTextMethod, Method: cp.method, Methods: cp.methods}).Validate(); err != nil {
		t.Fatal(err)
	}
}

// -text-method clipboard / ibus の固定
func TestTextMethodFixed(t *testing.T) {
	cp := newTestCapture(newTestHelper(t, "clipboard", nil, nil), &fakeSession{})
	if cp.method != ipc.TextMethodClipboard || len(cp.methods) != 1 {
		t.Fatalf("%s %v", cp.method, cp.methods)
	}
	reg := &fakeReg{global: "xkb:jp::jpn"}
	h := newTestHelper(t, "ibus", reg, nil)
	s := &fakeSession{}
	cp = newTestCapture(h, s)
	h.setTextMethod(cp, ipc.TextMethodClipboard) // ibus 固定ではクリップボードに切り替えない
	if err := cp.in.Text("い"); err != nil || len(s.clip) != 0 || !slices.Equal(reg.commits, []string{"い"}) {
		t.Fatalf("%v %v %v", err, s.clip, reg.commits)
	}
}

func TestParseSize(t *testing.T) {
	if w, h, err := parseSize("1280x720"); err != nil || w != 1280 || h != 720 {
		t.Fatalf("%d %d %v", w, h, err)
	}
	if w, h, err := parseSize(defaultVirtualSize); err != nil || w == 0 || h == 0 {
		t.Fatalf("既定値 %d %d %v", w, h, err)
	}
	for _, v := range []string{"", "1280", "1280x", "x720", "1280x720x1", "1281x720", "100x100", "7680x4320", "-1280x720", "1280X720", " 1280x720"} {
		if _, _, err := parseSize(v); err == nil {
			t.Errorf("%q は拒否するはず", v)
		}
	}
}
