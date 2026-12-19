package auth

import (
	"net"
	"sync"
	"time"
)

// 失敗回数の制限
const (
	MaxFailures   = 5                // この回数失敗したら
	LockoutPeriod = 5 * time.Minute  // この時間、ログイン・登録を受け付けない
	FailureWindow = 15 * time.Minute // 最後の失敗からこの時間が経てば数え直す
)

// GlobalKey は送信元を区別できないときの共通カウンタのキー。
const GlobalKey = "global"

// SourceKey は失敗回数を数える単位を返す。
// ループバックからの接続（tailscale serve の中継やローカルのブラウザ）は送信元を区別できないので、
// serve が付けるヘッダー（Tailscale-User-Login など）は信頼せず、全体共通のカウンタにまとめる。
func SourceKey(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return GlobalKey
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() {
		return GlobalKey
	}
	return ip.String()
}

type failState struct {
	fails int
	last  time.Time
	until time.Time
}

// Limiter は送信元ごとの失敗回数制限。
type Limiter struct {
	mu  sync.Mutex
	m   map[string]*failState
	now func() time.Time
}

// NewLimiter は空の制限器を作る。
func NewLimiter() *Limiter { return &Limiter{m: map[string]*failState{}, now: time.Now} }

// Allowed は key がロック中でなければ true を返す。ロック中なら残り時間を返す。
func (l *Limiter) Allowed(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.m[key]
	if st == nil {
		return true, 0
	}
	if now := l.now(); now.Before(st.until) {
		return false, st.until.Sub(now)
	}
	return true, 0
}

// Fail は失敗を 1 回記録する。この失敗でロックされたら true を返す。
func (l *Limiter) Fail(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	st := l.m[key]
	if st == nil {
		st = &failState{}
		l.m[key] = st
	}
	if now.Sub(st.last) > FailureWindow {
		st.fails = 0
	}
	st.fails++
	st.last = now
	if st.fails >= MaxFailures {
		st.fails = 0
		st.until = now.Add(LockoutPeriod)
		return true
	}
	return false
}

// Success は成功時に失敗回数を消す（ロック中の期限は残す）。
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if st := l.m[key]; st != nil {
		st.fails = 0
	}
}
