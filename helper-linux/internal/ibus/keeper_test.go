package ibus

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDaemon は ibus-daemon の偽物。デスクトップで実測した挙動（登録した接続を閉じると、
// 登録の一覧にないグローバルエンジンが外れる）を再現する。
type fakeDaemon struct {
	global   string
	connects int // 登録した接続を作った回数
	dials    int // 登録しない接続を作った回数
	closes   int // 登録した接続を閉じた回数
	unsets   int // 閉じたことでグローバルエンジンが外れた回数
	sets     []string
}

func (d *fakeDaemon) GlobalEngine() (string, error) { return d.global, nil }
func (d *fakeDaemon) SetGlobalEngine(n string) error {
	d.sets = append(d.sets, n)
	d.global = n
	return nil
}

type fakeReg struct {
	d      *fakeDaemon
	closed bool
	dead   bool
}

func (r *fakeReg) GlobalEngine() (string, error)  { return r.d.GlobalEngine() }
func (r *fakeReg) SetGlobalEngine(n string) error { return r.d.SetGlobalEngine(n) }
func (r *fakeReg) WaitFocus(time.Duration) bool   { return true }
func (r *fakeReg) Focused() bool                  { return true }
func (r *fakeReg) Commit(string) error            { return nil }
func (r *fakeReg) Alive() bool                    { return !r.closed && !r.dead }
func (r *fakeReg) Close() error {
	if !r.closed && !r.dead { // 既に切れた接続を閉じても ibus-daemon には何も起きない
		r.closed = true
		r.d.closes++
		r.d.global = "" // _component_destroy_cb → check_global_engine → set_global_engine(NULL)
		r.d.unsets++
	}
	return nil
}

type fakePlain struct{ d *fakeDaemon }

func (p fakePlain) GlobalEngine() (string, error)  { return p.d.GlobalEngine() }
func (p fakePlain) SetGlobalEngine(n string) error { return p.d.SetGlobalEngine(n) }
func (p fakePlain) Close() error                   { return nil }

func newKeeper(d *fakeDaemon, state string) (*Keeper, *[]*fakeReg) {
	var regs []*fakeReg
	k := &Keeper{
		Connect: func(func(string)) (Registered, error) {
			d.connects++
			r := &fakeReg{d: d}
			regs = append(regs, r)
			return r, nil
		},
		Dial:           func() (Plain, error) { d.dials++; return fakePlain{d}, nil },
		State:          state,
		Log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		EnsureTries:    3,
		EnsureInterval: time.Millisecond,
	}
	return k, &regs
}

func statePath(t *testing.T) string {
	return filepath.Join(t.TempDir(), "state", "y2-remote", "ibus-engine-before")
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// 接続を保つ方式：1 回の起動中に画面共有の開始と終了を 2 回くり返しても、登録した接続は 1 本のまま閉じず、
// どちらの終了後も元のエンジンに戻り、「外れる」処理を通らない
func TestKeeperStartStopTwice(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	st := statePath(t)
	k, regs := newKeeper(d, st)
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		c, err := k.Start()
		if err != nil || c == nil {
			t.Fatalf("%d 回目の開始: %v", i+1, err)
		}
		if d.global != EngineName || !exists(st) {
			t.Fatalf("%d 回目：切り替わっていない %q 記録=%v", i+1, d.global, exists(st))
		}
		if err := k.Stop(); err != nil {
			t.Fatal(err)
		}
		if d.global != "xkb:jp::jpn" || exists(st) {
			t.Fatalf("%d 回目：戻っていない %q 記録=%v", i+1, d.global, exists(st))
		}
	}
	if d.connects != 1 || d.closes != 0 || d.unsets != 0 || d.dials != 0 {
		t.Fatalf("接続 %d 回、閉じた %d 回、外れた %d 回、登録しない接続 %d 回", d.connects, d.closes, d.unsets, d.dials)
	}
	if (*regs)[0].closed {
		t.Fatal("登録した接続を閉じた")
	}
	// 終了：閉じると外れるが、登録しない接続で設定し直す
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if d.global != "xkb:jp::jpn" || d.closes != 1 || d.unsets != 1 || d.dials != 1 {
		t.Fatalf("終了後 %q 閉じた %d 外れた %d 登録しない接続 %d", d.global, d.closes, d.unsets, d.dials)
	}
	if err := k.Close(); err != nil { // 二度目は何もしない
		t.Fatal(err)
	}
}

// 画面共有の途中で終了：元に戻してから閉じ、外れたら設定し直す
func TestKeeperCloseWhileActive(t *testing.T) {
	d := &fakeDaemon{global: "anthy"}
	st := statePath(t)
	k, _ := newKeeper(d, st)
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	if err := k.Close(); err != nil {
		t.Fatal(err)
	}
	if d.global != "anthy" || exists(st) {
		t.Fatalf("終了後 %q 記録=%v", d.global, exists(st))
	}
}

// 異常終了（Stop も Close も呼ばれない）：接続が切れてエンジンが外れる。次の起動の Recover が記録から戻す
func TestKeeperRecoverAfterCrash(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	st := statePath(t)
	k, regs := newKeeper(d, st)
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	(*regs)[0].Close() // プロセスが落ちて ibus-daemon が接続を閉じた
	if d.global != "" || !exists(st) {
		t.Fatalf("異常終了後 %q 記録=%v", d.global, exists(st))
	}
	k2, _ := newKeeper(d, st)
	if err := k2.Recover(); err != nil {
		t.Fatal(err)
	}
	if d.global != "xkb:jp::jpn" || exists(st) {
		t.Fatalf("復元後 %q 記録=%v", d.global, exists(st))
	}
}

// 接続が切れていたら（ibus-daemon の再起動など）、次の開始で接続し直す
func TestKeeperReconnects(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, regs := newKeeper(d, statePath(t))
	if err := k.Open(); err != nil {
		t.Fatal(err)
	}
	(*regs)[0].dead = true
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	if d.connects != 2 {
		t.Fatalf("接続し直していない: %d", d.connects)
	}
	if err := k.Stop(); err != nil || d.global != "xkb:jp::jpn" {
		t.Fatalf("%v %q", err, d.global)
	}
}

// 画面共有の間に利用者が別の入力ソースを選んだら、終了時も終了後もその選択を保つ
func TestKeeperRespectsUserChoice(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	if _, err := k.Start(); err != nil {
		t.Fatal(err)
	}
	d.global = "anthy"
	if err := k.Stop(); err != nil || d.global != "anthy" {
		t.Fatalf("%v %q", err, d.global)
	}
	if err := k.Close(); err != nil || d.global != "anthy" {
		t.Fatalf("%v %q", err, d.global)
	}
}

// 確定文字列の前に、外から変えられたグローバルエンジンを戻したときだけ OnReassert が呼ばれる（2026-12-19 追加）
func TestCommitterOnReassert(t *testing.T) {
	d := &fakeDaemon{global: "xkb:jp::jpn"}
	k, _ := newKeeper(d, statePath(t))
	c, err := k.Start()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	c.OnReassert = func() { n++ }
	if err := c.CommitText("あ"); err != nil || n != 0 {
		t.Fatalf("変わっていなければ呼ばない: err=%v n=%d", err, n)
	}
	d.global = "anthy" // 入力ソースの切り替え（Super+Space など）
	if err := c.CommitText("い"); err != nil || n != 1 || d.global != EngineName {
		t.Fatalf("戻したら 1 回呼ぶ: err=%v n=%d global=%q", err, n, d.global)
	}
	if err := c.CommitText("う"); err != nil || n != 1 {
		t.Fatalf("戻した後は呼ばない: err=%v n=%d", err, n)
	}
	k.Stop()
}
