package server

import (
	"fmt"
	"math"
	"time"
)

// 無操作の切断（2026-12-19 追加）。クライアントからの入力（ポインタの移動を含む。rtc.Peer.LastInput）が
// IdleTimeout の間ないとき、ゲートウェイが接続を切る。切る IdleWarn 前に、クライアントに予告（idle_warning）を送る。
// 予告の後に入力があれば、予告を取り消し（idle_cleared）、時間を数え直す。

// 既定の時間（gateway のフラグ -idle-timeout・-idle-warn の既定）
const (
	DefaultIdleTimeout = 30 * time.Minute
	DefaultIdleWarn    = time.Minute
	// MinIdleTimeout は、無操作の切断を有効にするときの最小の時間（試験で短くするときの下限）
	MinIdleTimeout = 4 * time.Second
)

// ValidateIdle は、無操作の切断の時間を確かめる。timeout が 0 なら無効（warn は見ない）。
func ValidateIdle(timeout, warn time.Duration) error {
	if timeout == 0 {
		return nil
	}
	if timeout < MinIdleTimeout {
		return fmt.Errorf("無操作で切るまでの時間は %v 以上か、0（無効）にしてください（指定: %v）", MinIdleTimeout, timeout)
	}
	if warn <= 0 || warn >= timeout {
		return fmt.Errorf("予告の時間は 0 より長く、切るまでの時間（%v）より短くしてください（指定: %v）", timeout, warn)
	}
	return nil
}

// EffectiveIdle は、指定の時間から実際に使う時間を決めて確かめる（gateway の -idle-timeout・-idle-warn と check-idle）。
// timeout が 0 なら無効（warn は 0 にする）。warn が timeout の半分より長ければ半分にする。
func EffectiveIdle(timeout, warn time.Duration) (time.Duration, time.Duration, error) {
	if timeout == 0 {
		return 0, 0, nil
	}
	warn = min(warn, timeout/2)
	if err := ValidateIdle(timeout, warn); err != nil {
		return 0, 0, err
	}
	return timeout, warn, nil
}

// DescribeIdle は、無操作の切断の設定の表し方（ログと check-idle の出力）
func DescribeIdle(timeout, warn time.Duration) string {
	if timeout == 0 {
		return "無効（切らない）"
	}
	return fmt.Sprintf("%v で切る（%v 前に予告）", timeout, warn)
}

// DefaultHostLayout はホストのキー配列の既定（-host-layout）。
const DefaultHostLayout = "us"

// validHostLayouts は web/keyinput.js が知っているキー配列。
var validHostLayouts = map[string]bool{"us": true, "jp": true}

type idleAction int

const (
	idleNone   idleAction = iota
	idleWarn              // 予告を送る（残り時間つき）
	idleClear             // 予告を取り消す（予告の後に入力があった）
	idleExpire            // 接続を切る
)

// idleWatch は、1 つの接続の無操作の状態（予告を送ったか）を持つ。ゴルーチン 1 つ（watchSession）から使う。
type idleWatch struct {
	timeout, warn time.Duration
	warned        bool
}

// step は、今の時刻と最後の入力の時刻から、することを決める。remaining は切るまでの残り時間（予告のとき）。
func (w *idleWatch) step(now, last time.Time) (act idleAction, remaining time.Duration) {
	if w.timeout <= 0 {
		return idleNone, 0
	}
	idle := now.Sub(last)
	switch {
	case idle >= w.timeout:
		return idleExpire, 0
	case idle >= w.timeout-w.warn:
		if w.warned {
			return idleNone, 0
		}
		w.warned = true
		return idleWarn, w.timeout - idle
	case w.warned:
		w.warned = false
		return idleClear, 0
	}
	return idleNone, 0
}

// idleWarningMsg は、クライアントへの予告（control チャネル）。remaining_s は切るまでの残りの秒数（切り上げ）
func idleWarningMsg(remaining, timeout time.Duration) map[string]any {
	return map[string]any{"type": "idle_warning", "remaining_s": int(math.Ceil(remaining.Seconds())), "timeout_s": int(timeout.Seconds())}
}

// idleMinutes は、切断の知らせの文言に使う時間の表し方（1 分以上なら分、それより短ければ秒）
func idleMinutes(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d 分", int(d/time.Minute))
	}
	return fmt.Sprintf("%d 秒", int(d.Round(time.Second)/time.Second))
}
