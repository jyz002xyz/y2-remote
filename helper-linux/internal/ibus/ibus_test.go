package ibus

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"
)

// シリアライズの形は ibus-daemon（1.5.34）が返す IBusEngineDesc と同じでなければならない
func TestSignatures(t *testing.T) {
	if got := NewText("日本語").Signature().String(); got != "(sa{sv}sv)" {
		t.Errorf("IBusText: %s", got)
	}
	comp := NewComponent()
	if got := comp.Signature().String(); got != "(sa{sv}ssssssssavav)" {
		t.Errorf("IBusComponent: %s", got)
	}
	engines := comp.Value().(component).Engines
	if len(engines) != 1 {
		t.Fatal("エンジンは 1 つ")
	}
	// ibus-daemon の GetEnginesByNames の応答（anthy）と同じ形：'IBusEngineDesc', a{sv}, 8 個の s, u, 8 個の s
	if got := engines[0].Signature().String(); got != "(sa{sv}ssssssssussssssss)" {
		t.Errorf("IBusEngineDesc: %s", got)
	}
	if n, err := EngineNameOf(dbus.MakeVariant([]any{"IBusEngineDesc", map[string]dbus.Variant{}, EngineName})); err != nil || n != EngineName {
		t.Errorf("EngineNameOf: %q %v", n, err)
	}
	if _, err := EngineNameOf(dbus.MakeVariant([]any{"IBusText", map[string]dbus.Variant{}, "x"})); err == nil {
		t.Error("IBusEngineDesc 以外はエラー")
	}
	txt := NewText("あ").Value().(ibusText)
	if txt.Type != "IBusText" || txt.Text != "あ" || txt.Attrs.Signature().String() != "(sa{sv}av)" {
		t.Errorf("IBusText の中身: %+v", txt)
	}
}

func TestParseAddressFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x-unix-wayland-0")
	os.WriteFile(p, []byte("# This file is created by ibus-daemon, please do not modify it.\n# comment\nIBUS_ADDRESS=unix:path=/home/u/.cache/ibus/dbus-abc,guid=0123\nIBUS_DAEMON_PID=1234\n"), 0o600)
	addr, pid, err := ParseAddressFile(p)
	if err != nil || addr != "unix:path=/home/u/.cache/ibus/dbus-abc,guid=0123" || pid != 1234 {
		t.Errorf("%q %d %v", addr, pid, err)
	}
	os.WriteFile(p, []byte("IBUS_DAEMON_PID=1\n"), 0o600)
	if _, _, err := ParseAddressFile(p); err == nil {
		t.Error("アドレスがなければエラー")
	}
}

func TestEngineKeysPassThroughAndFocus(t *testing.T) {
	b := &Bus{engines: map[dbus.ObjectPath]*Engine{}, focusCh: make(chan struct{}, 1)}
	e1 := &Engine{path: "/e/1", b: b}
	e2 := &Engine{path: "/e/2", b: b}
	if handled, _ := e1.ProcessKeyEvent(0x61, 30, 0); handled {
		t.Error("キーは処理しない（素通し）")
	}
	if b.Focused() {
		t.Fatal("初期状態はフォーカスなし")
	}
	e1.FocusIn()
	if !b.Focused() || b.focused != e1 {
		t.Fatal("FocusIn で e1")
	}
	e2.FocusIn()
	e1.FocusOut() // 古いエンジンの FocusOut は e2 のフォーカスを消さない
	if b.focused != e2 {
		t.Fatal("e2 のフォーカスが残るはず")
	}
	e2.FocusOut()
	if b.Focused() {
		t.Fatal("FocusOut でフォーカスなし")
	}
	b.engines[e2.path] = e2
	b.latest = e2
	e2.FocusInId("/ic/1", "gnome-shell")
	b.engines[e2.path] = e2
	if v, _ := (engineProps{}).Get(engineIface, "FocusId"); v.Value() != false {
		t.Error("FocusId は false")
	}
}

// ---- Switcher ----

type fakeAPI struct {
	cur   string
	sets  []string
	fail  bool
	rdErr bool
}

func (f *fakeAPI) GlobalEngine() (string, error) {
	if f.rdErr {
		return "", errors.New("read")
	}
	return f.cur, nil
}

func (f *fakeAPI) SetGlobalEngine(n string) error {
	if f.fail {
		return errors.New("set")
	}
	f.sets = append(f.sets, n)
	f.cur = n
	return nil
}

func newSwitcher(t *testing.T, api *fakeAPI) *Switcher {
	return &Switcher{API: api, State: filepath.Join(t.TempDir(), "state", "y2-remote", "ibus-engine-before"),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func readState(t *testing.T, s *Switcher) (string, bool) {
	b, err := os.ReadFile(s.State)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b), true
}

func TestActivateRestore(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	if err := s.Activate(); err != nil {
		t.Fatal(err)
	}
	if api.cur != EngineName {
		t.Fatalf("切り替わっていない: %s", api.cur)
	}
	if st, ok := readState(t, s); !ok || st != "anthy\n" {
		t.Fatalf("記録: %q %v", st, ok)
	}
	if fi, _ := os.Stat(s.State); fi.Mode().Perm() != 0o600 {
		t.Errorf("記録の権限: %v", fi.Mode())
	}
	if err := s.Activate(); err != nil || len(api.sets) != 1 {
		t.Fatalf("二重の切り替え: %v %v", err, api.sets)
	}
	if got, err := s.Restore(); err != nil || got != "anthy" {
		t.Fatal(got, err)
	}
	if api.cur != "anthy" {
		t.Fatalf("戻っていない: %s", api.cur)
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("記録は消えるはず")
	}
	if _, err := s.Restore(); err != nil || len(api.sets) != 2 {
		t.Fatalf("二重の復元: %v %v", err, api.sets)
	}
}

func TestRestoreRespectsUserChoice(t *testing.T) {
	api := &fakeAPI{cur: "xkb:jp::jpn"}
	s := newSwitcher(t, api)
	s.Activate()
	api.cur = "anthy" // 切り替え中に利用者が入力ソースを選んだ
	if got, err := s.Restore(); err != nil || got != "" {
		t.Fatal(err)
	}
	if api.cur != "anthy" || len(api.sets) != 1 {
		t.Fatalf("利用者の選択を上書きした: %s %v", api.cur, api.sets)
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("記録は消えるはず")
	}
}

func TestRestoreFailureKeepsState(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	s.Activate()
	api.fail = true
	if _, err := s.Restore(); err == nil {
		t.Fatal("失敗はエラー")
	}
	if st, ok := readState(t, s); !ok || st != "anthy\n" {
		t.Fatal("失敗したら記録を残す（次の起動時に戻す）")
	}
}

func TestActivateFailureRemovesState(t *testing.T) {
	api := &fakeAPI{cur: "anthy", fail: true}
	s := newSwitcher(t, api)
	if err := s.Activate(); err == nil {
		t.Fatal("失敗はエラー")
	}
	if _, ok := readState(t, s); ok {
		t.Fatal("切り替えに失敗したら記録を残さない")
	}
}

func TestReassert(t *testing.T) {
	api := &fakeAPI{cur: "anthy"}
	s := newSwitcher(t, api)
	if _, err := s.Reassert(); err == nil {
		t.Fatal("切り替え前はエラー")
	}
	s.Activate()
	if re, err := s.Reassert(); err != nil || re {
		t.Fatalf("変わっていなければ何もしない: %v %v", re, err)
	}
	api.cur = "xkb:jp::jpn" // ロック画面の解除などで GNOME が入力ソースを設定し直した
	if re, err := s.Reassert(); err != nil || !re || api.cur != EngineName {
		t.Fatalf("戻すはず: %v %v %s", re, err, api.cur)
	}
	s.Restore()
	if api.cur != "anthy" {
		t.Fatalf("元（切り替えの前）に戻る: %s", api.cur)
	}
}

func TestRecover(t *testing.T) {
	cases := []struct {
		name   string
		record string
		cur    string
		want   string
		sets   int
	}{
		{"自分のエンジンのまま", "anthy\n", EngineName, "anthy", 1},
		{"未設定", "xkb:jp::jpn\n", "", "xkb:jp::jpn", 1},
		{"利用者が別のものを選んだ", "anthy\n", "xkb:jp::jpn", "xkb:jp::jpn", 0},
		{"記録が不正", EngineName + "\n", EngineName, EngineName, 0},
	}
	for _, c := range cases {
		api := &fakeAPI{cur: c.cur}
		s := newSwitcher(t, api)
		os.MkdirAll(filepath.Dir(s.State), 0o700)
		os.WriteFile(s.State, []byte(c.record), 0o600)
		if err := s.Recover(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if api.cur != c.want || len(api.sets) != c.sets {
			t.Errorf("%s: cur=%s sets=%v", c.name, api.cur, api.sets)
		}
		if _, ok := readState(t, s); ok {
			t.Errorf("%s: 記録は消えるはず", c.name)
		}
	}
	// 記録がなければ何もしない
	api := &fakeAPI{cur: "anthy", rdErr: true}
	if err := newSwitcher(t, api).Recover(); err != nil || len(api.sets) != 0 {
		t.Errorf("記録なし: %v", err)
	}
}

func TestStatePath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/x/state")
	if p, _ := StatePath(); p != "/x/state/y2-remote/ibus-engine-before" {
		t.Error(p)
	}
	t.Setenv("XDG_STATE_HOME", "relative")
	t.Setenv("HOME", "/home/u")
	if p, _ := StatePath(); p != "/home/u/.local/state/y2-remote/ibus-engine-before" {
		t.Error(p)
	}
}

// 登録した接続を閉じた後にグローバルエンジンが外れた場合（2026-12-15 のデスクトップでの実測）に設定し直す
func TestEnsureEngine(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	api := &fakeAPI{cur: ""}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || api.cur != "xkb:jp::jpn" || len(api.sets) != 1 {
		t.Fatalf("未設定なら設定し直す: %v %s %v", err, api.cur, api.sets)
	}
	api = &fakeAPI{cur: EngineName}
	if err := EnsureEngine(api, "anthy", 3, 0, log); err != nil || api.cur != "anthy" {
		t.Fatalf("自分のエンジンのままなら設定し直す: %v %s", err, api.cur)
	}
	api = &fakeAPI{cur: "xkb:jp::jpn"}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || len(api.sets) != 0 {
		t.Fatalf("戻っていれば何もしない: %v %v", err, api.sets)
	}
	api = &fakeAPI{cur: "mozc-jp"}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err != nil || len(api.sets) != 0 {
		t.Fatalf("利用者の選択は上書きしない: %v %v", err, api.sets)
	}
	api = &fakeAPI{cur: "", fail: true}
	if err := EnsureEngine(api, "xkb:jp::jpn", 3, 0, log); err == nil {
		t.Fatal("戻せなければエラー")
	}
}
