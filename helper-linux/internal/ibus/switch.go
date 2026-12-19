package ibus

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// API はグローバルエンジンの読み書き（Bus が実装する。単体テストでは偽物を使う）。
type API interface {
	GlobalEngine() (string, error)
	SetGlobalEngine(name string) error
}

// StatePath は、切り替える前のエンジン名を記録するファイル（$XDG_STATE_HOME/y2-remote/ibus-engine-before）。
func StatePath() (string, error) {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" || !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(dir, "y2-remote", "ibus-engine-before"), nil
}

// Switcher は、グローバルエンジンを y2-remote-commit に切り替え、元に戻す。
// 切り替える前のエンジン名をファイルに記録し、異常終了で戻し損ねても、次の起動時（Recover）に戻せるようにする。
type Switcher struct {
	API   API
	State string // 記録ファイルのパス
	Log   *slog.Logger

	mu     sync.Mutex
	before string // 切り替える前のエンジン名（切り替え中のみ非空）
	on     bool
}

// Recover は、前回戻し損ねた記録があれば、グローバルエンジンを記録の値に戻す。
// 現在のグローバルエンジンが y2-remote-commit か未設定のときだけ戻す（利用者がその後に別の入力ソースを選んでいれば、
// その選択を尊重して上書きしない）。記録は消す。
func (s *Switcher) Recover() error {
	b, err := os.ReadFile(s.State)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	before := strings.TrimSpace(string(b))
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return fmt.Errorf("現在のグローバルエンジンを読めません: %w", err)
	}
	switch {
	case before == "" || before == EngineName:
		s.Log.Warn("前回の IBus のエンジンの記録が不正なため、戻さずに消します", "record", before)
	case cur == EngineName || cur == "":
		if err := s.API.SetGlobalEngine(before); err != nil {
			return fmt.Errorf("前回戻し損ねた IBus のエンジンを戻せません: %w", err)
		}
		s.Log.Warn("前回の終了で戻し損ねた IBus のエンジンを戻しました", "engine", before, "was", orNone(cur))
	default:
		s.Log.Info("前回の IBus のエンジンの記録がありましたが、現在は別のエンジンが選ばれているため戻しません",
			"record", before, "current", cur)
	}
	return os.Remove(s.State)
}

// Activate は現在のグローバルエンジンを記録してから y2-remote-commit に切り替える。既に切り替え中なら何もしない。
func (s *Switcher) Activate() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.on {
		return nil
	}
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return fmt.Errorf("現在のグローバルエンジンを読めません: %w", err)
	}
	if cur == EngineName {
		// 自分のエンジンのまま残っている（Recover で戻せなかったなど）。戻し先が分からないので、既定の入力ソースにする
		cur = ""
	}
	if err := writeState(s.State, cur); err != nil {
		return fmt.Errorf("切り替える前のエンジン名を記録できません: %w", err)
	}
	if err := s.API.SetGlobalEngine(EngineName); err != nil {
		_ = os.Remove(s.State)
		return fmt.Errorf("グローバルエンジンを切り替えられません: %w", err)
	}
	s.before, s.on = cur, true
	s.Log.Info("IBus のグローバルエンジンを切り替えました（接続中はローカルのキーボードでの日本語変換は使えません）",
		"engine", EngineName, "before", orNone(cur))
	return nil
}

// Reassert は、切り替え中にグローバルエンジンが外から変えられていたら、y2-remote-commit に戻す
// （確定文字列を渡す直前に呼ぶ）。戻したら true。
func (s *Switcher) Reassert() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return false, errors.New("グローバルエンジンを切り替えていません")
	}
	cur, err := s.API.GlobalEngine()
	if err != nil {
		return false, err
	}
	if cur == EngineName {
		return false, nil
	}
	if err := s.API.SetGlobalEngine(EngineName); err != nil {
		return false, err
	}
	s.Log.Warn("IBus のグローバルエンジンが外から変えられていたため、y2-remote-commit に戻しました", "was", orNone(cur))
	return true, nil
}

// Restore は切り替える前のエンジンに戻し、記録を消す。戻したエンジンの名前を返す（戻さなかったときは ""）。
// 切り替えていなければ何もしない。何度呼んでもよい。
func (s *Switcher) Restore() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.on {
		return "", nil
	}
	s.on = false
	before := s.before
	s.before = ""
	target := before
	if target == "" {
		// 切り替える前が未設定だった（戻し先が分からない）。利用者に入力ソースを選び直してもらう
		s.Log.Warn("切り替える前の IBus のエンジンが未設定だったため、戻し先がありません。入力ソースを選び直してください")
		return "", os.Remove(s.State)
	}
	cur, err := s.API.GlobalEngine()
	if err == nil && cur != EngineName && cur != "" {
		// 切り替え中に利用者が別の入力ソースを選んだ。その選択を尊重する
		s.Log.Info("IBus のグローバルエンジンは既に別のものに変わっているため、戻しません", "current", cur, "before", before)
		return "", os.Remove(s.State)
	}
	if err := s.API.SetGlobalEngine(target); err != nil {
		// 記録は残し、次の起動時の Recover に任せる
		return "", fmt.Errorf("IBus のエンジンを戻せません（次の起動時に戻します）: %w", err)
	}
	s.Log.Info("IBus のグローバルエンジンを戻しました", "engine", target)
	return target, os.Remove(s.State)
}

// EnsureEngine は、グローバルエンジンが target のままであることを確かめる（tries 回、interval ごと）。
// 未設定か y2-remote-commit になっていれば target に設定し直す。利用者が別のエンジンを選んでいれば何もしない。
// 登録した接続を閉じた後に、デスクトップの ibus-daemon でグローバルエンジンが外れることがあるため（2026-12-15 の実測）。
func EnsureEngine(api API, target string, tries int, interval time.Duration, log *slog.Logger) error {
	var last error
	for i := 0; i < tries; i++ {
		time.Sleep(interval)
		cur, err := api.GlobalEngine()
		if err != nil {
			last = err
			continue
		}
		switch cur {
		case target:
			if i > 0 {
				log.Info("IBus のグローバルエンジンが戻ったことを確かめました", "engine", target)
			}
			return nil
		case "", EngineName:
			log.Warn("IBus のグローバルエンジンが外れたため、設定し直します", "engine", target, "current", orNone(cur))
			if err := api.SetGlobalEngine(target); err != nil {
				last = err
			}
		default:
			log.Info("IBus のグローバルエンジンは利用者が選んだものに変わっているため、そのままにします", "current", cur)
			return nil
		}
	}
	if last == nil {
		last = errors.New("設定し直しても戻りません")
	}
	return fmt.Errorf("IBus のグローバルエンジンを %s に戻せません: %w", target, last)
}

func writeState(path, engine string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(engine+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func orNone(s string) string {
	if s == "" {
		return "（未設定）"
	}
	return s
}

// ---- 確定文字列の入力 ----

// FocusBus は、確定文字列を渡す先（登録したエンジンのフォーカスと CommitText。Bus が実装する）。
type FocusBus interface {
	WaitFocus(d time.Duration) bool
	Focused() bool
	Commit(text string) error
}

// Committer は、IBus のエンジンで確定文字列を入力する（inject.TextCommitter を満たす）。
type Committer struct {
	Bus      FocusBus
	Switcher *Switcher
	// FocusWait は、エンジンを切り替え直した後にフォーカスを待つ上限。
	FocusWait time.Duration
	// OnReassert は、グローバルエンジンが外から変えられていて y2-remote-commit に戻したときに呼ばれる（nil でよい）。
	// helper-linux はゲートウェイへ ime_reverted を送り、クライアントに手元の IME を使うよう知らせる（2026-12-19 追加）
	OnReassert func()
}

// CommitText は確定文字列を渡す。グローバルエンジンが外から変えられていれば戻してから渡す。
func (c *Committer) CommitText(text string) error {
	re, err := c.Switcher.Reassert()
	if err != nil {
		return err
	}
	if re && c.OnReassert != nil {
		c.OnReassert()
	}
	if re || !c.Bus.Focused() {
		c.Bus.WaitFocus(c.FocusWait)
	}
	if !c.Bus.Focused() {
		return ErrNoFocus
	}
	return c.Bus.Commit(text)
}
