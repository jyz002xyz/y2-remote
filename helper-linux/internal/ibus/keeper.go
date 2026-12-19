package ibus

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Registered は、エンジンを登録した接続（*Bus が実装する。単体テストでは偽物を使う）。
type Registered interface {
	API
	FocusBus
	Alive() bool
	Close() error
}

// Plain は、エンジンを登録しない接続（グローバルエンジンの確認と設定し直し、起動時の復元に使う）。
type Plain interface {
	API
	Close() error
}

// Keeper は、helper-linux が動いている間、エンジンを登録した接続を保ち続ける（2026-12-15 決定）。
//
// グローバルエンジンの切り替え（y2-remote-commit への切り替えと元への復元）は、画面共有の開始（Start）と
// 終了（Stop）のときだけ行い、接続は閉じない。登録した接続を閉じると、ibus-daemon が登録の一覧にない
// エンジン（xkb:* など）を見つけられずにグローバルエンジンを外す（docs/ARCHITECTURE.md）ため、
// 通常の切断ではその処理を通らないようにする。接続を閉じる helper-linux の終了時（Close）と、異常終了後の
// 次の起動時（Recover）だけ、登録しない接続で確かめて設定し直す。
type Keeper struct {
	Connect func(onChanged func(string)) (Registered, error) // 登録した接続を作る
	Dial    func() (Plain, error)                            // 登録しない接続を作る
	State   string                                           // 切り替える前のエンジン名の記録ファイル
	Log     *slog.Logger
	// Ensure* は、登録しない接続での確認の回数と間隔。
	EnsureTries    int
	EnsureInterval time.Duration
	// FocusWait は、確定文字列を渡す前にフォーカスを待つ上限。
	FocusWait time.Duration

	mu     sync.Mutex
	conn   Registered
	sw     *Switcher
	active bool
}

// Recover は、前回の異常終了で戻し損ねたエンジンを、登録しない接続で戻す（起動時に呼ぶ）。
func (k *Keeper) Recover() error {
	p, err := k.Dial()
	if err != nil {
		return err
	}
	defer p.Close()
	return (&Switcher{API: p, State: k.State, Log: k.Log}).Recover()
}

// Open は、エンジンを登録した接続がなければ（切れていれば）作る。起動時と、画面共有の開始時に呼ぶ。
func (k *Keeper) Open() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.openLocked()
}

func (k *Keeper) openLocked() error {
	if k.conn != nil && k.conn.Alive() {
		return nil
	}
	if k.conn != nil {
		k.Log.Warn("IBus への接続が切れていたため、接続し直します（ibus-daemon の再起動など）")
		k.conn.Close()
		k.conn, k.sw = nil, nil
	}
	c, err := k.Connect(k.onChanged)
	if err != nil {
		return err
	}
	k.conn = c
	k.sw = &Switcher{API: c, State: k.State, Log: k.Log}
	k.Log.Info("IBus にエンジン y2-remote-commit を登録しました（helper-linux の終了まで登録したままにします）")
	return nil
}

func (k *Keeper) onChanged(name string) {
	k.mu.Lock()
	active := k.active
	k.mu.Unlock()
	if active && name != EngineName {
		k.Log.Info("IBus のグローバルエンジンが変わりました（次の確定文字列の前に y2-remote-commit に戻します）", "engine", name)
	}
}

// Start は、画面共有の開始時にグローバルエンジンを y2-remote-commit に切り替え、確定文字列の渡し先を返す。
func (k *Keeper) Start() (*Committer, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if err := k.openLocked(); err != nil {
		return nil, err
	}
	if err := k.sw.Activate(); err != nil {
		return nil, err
	}
	k.active = true
	return &Committer{Bus: k.conn, Switcher: k.sw, FocusWait: k.FocusWait}, nil
}

// Stop は、画面共有の終了時にグローバルエンジンを元に戻す。登録した接続は閉じない。
func (k *Keeper) Stop() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.stopLocked()
}

func (k *Keeper) stopLocked() error {
	if !k.active {
		return nil
	}
	k.active = false
	restored, err := k.sw.Restore()
	if err != nil {
		return err
	}
	if restored != "" {
		// 接続を閉じないので外れないはずだが、念のため確かめる（外れていれば設定し直す）
		return EnsureEngine(k.conn, restored, k.EnsureTries, k.EnsureInterval, k.Log)
	}
	return nil
}

// Close は、helper-linux の終了時に呼ぶ：切り替え中なら戻し、登録した接続を閉じ、
// 登録しない接続でグローバルエンジンが外れていないかを確かめる（外れていれば設定し直す）。
func (k *Keeper) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.conn == nil {
		return nil
	}
	var errs []error
	if err := k.stopLocked(); err != nil {
		errs = append(errs, err)
	}
	cur, err := k.conn.GlobalEngine()
	if err != nil {
		cur = ""
	}
	k.conn.Close()
	k.conn, k.sw = nil, nil
	if cur == "" || cur == EngineName {
		// 戻し先が分からない（戻せなかった記録は次の起動時の Recover が使う）
		return errors.Join(errs...)
	}
	p, err := k.Dial()
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("IBus のエンジンを確かめられません: %w", err))...)
	}
	defer p.Close()
	if err := EnsureEngine(p, cur, k.EnsureTries, k.EnsureInterval, k.Log); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
