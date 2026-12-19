// Package settings は、ゲートウェイの設定を起動したまま読み書きする（docs/SETTINGS.md）。
// 値の検証、設定ファイルへの書き込み、監査ログへの記録、反映（即時か再起動か）、確定がなければ元に戻す仕組みを、ここにまとめる。
// CLI（y2-remotectl）と GUI（y2-remote-settings）は、管理用ソケット（gateway/internal/admin）を通してここを使う。
package settings

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
)

// 項目の種類
const (
	KindServer = "server" // サーバーの設定
	KindClient = "client" // 端末の既定値
)

// 再起動の要否と、項目の範囲の上限
const (
	MinPort        = 1024
	MaxIdleTimeout = 24 * time.Hour
	MaxAllowHosts  = 16
	MaxRPName      = 64
)

// item は設定の 1 項目の定義。
type item struct {
	key     string
	label   string // 表示名（日本語）
	kind    string
	typ     string // addr・ip・port・dns・string・list・path・duration・bool・enum
	restart bool   // 変更に再起動が要る
	secret  bool   // 値を監査ログに残さない（今は該当なし）
	choices []string
	min     string
	max     string
	// norm は 1 つの値を確かめ、正規化した値を返す（並びの項目では要素ごとに呼ぶ）
	norm func(v string) (string, error)
}

func (it *item) list() bool { return it.typ == "list" }

// items は管理用ソケットから読み書きできる項目（表示の順）。
var items = []*item{
	{key: "listen", label: "待ち受け（IP:ポート）", kind: KindServer, typ: "addr", restart: true, min: strconv.Itoa(MinPort), max: "65535", norm: normListen},
	{key: "ice-ip", label: "ICE の IP", kind: KindServer, typ: "ip", restart: true, norm: normICEIP},
	{key: "ice-port", label: "ICE のポート", kind: KindServer, typ: "port", restart: true, min: strconv.Itoa(MinPort), max: "65535", norm: normPort},
	{key: "rp-id", label: "RP ID", kind: KindServer, typ: "dns", restart: true, norm: normRPID},
	{key: "rp-name", label: "RP の表示名", kind: KindServer, typ: "string", restart: true, max: strconv.Itoa(MaxRPName), norm: normRPName},
	{key: "allow-host", label: "許可する Host", kind: KindServer, typ: "list", restart: true, max: strconv.Itoa(MaxAllowHosts), norm: normAllowHost},
	{key: "tls-cert", label: "TLS の証明書", kind: KindServer, typ: "path", restart: true, norm: normPath},
	{key: "tls-key", label: "TLS の秘密鍵", kind: KindServer, typ: "path", restart: true, norm: normPath},
	{key: "idle-timeout", label: "無操作で切るまでの時間", kind: KindServer, typ: "duration", min: "0", max: MaxIdleTimeout.String(), norm: normIdleTimeout},
	{key: "idle-warn", label: "無操作の予告", kind: KindServer, typ: "duration", max: MaxIdleTimeout.String(), norm: normIdleWarn},
	{key: "host-layout", label: "ホストのキー配列", kind: KindServer, typ: "enum", choices: []string{"us", "jp"}, norm: enum("us", "jp")},
	{key: "client-low-latency", label: "低遅延の再生", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-cursor-local", label: "ホストのカーソルを手元で描く", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-hud-details", label: "HUD の詳細を開いておく", kind: KindClient, typ: "bool", norm: normBool},
	{key: "client-text-method", label: "確定文字列の入れ方", kind: KindClient, typ: "enum", choices: []string{"ibus", "clipboard"}, norm: enum("ibus", "clipboard")},
}

var itemByKey = func() map[string]*item {
	m := map[string]*item{}
	for _, it := range items {
		m[it.key] = it
	}
	return m
}()

// Keys は管理できる項目の名前を、表示の順に返す。
func Keys() []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.key
	}
	return out
}

// unmanaged は、フラグではあるが管理用ソケットからは変えられない項目（理由を知らせるため）。
var unmanaged = map[string]bool{"web": true, "socket": true, "admin-socket": true, "cred-dir": true, "audit-log": true, "debug": true,
	"config": true, "settings-trial": true}

// normalize は、ファイルから読んだ値をできるだけ正規化する（解釈できなければそのまま。比較と表示のため）。
func (it *item) normalize(v string) string {
	if n, err := it.norm(v); err == nil {
		return n
	}
	return v
}

func splitHostPort(v string) (string, int, error) {
	host, ps, err := net.SplitHostPort(v)
	if err != nil {
		return "", 0, fmt.Errorf("「IP:ポート」の形で書いてください（%v）", err)
	}
	p, err := strconv.Atoi(ps)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, fmt.Errorf("ポート番号が不正です %q", ps)
	}
	return host, p, nil
}

func normListen(v string) (string, error) {
	host, port, err := splitHostPort(v)
	if err != nil {
		return "", err
	}
	if host == "tailscale" {
		return net.JoinHostPort(host, strconv.Itoa(port)), nil
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return "", fmt.Errorf("IP アドレスか tailscale を書いてください（%q）", host)
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(port)), nil
}

func normICEIP(v string) (string, error) {
	if v == "" || v == "tailscale" {
		return v, nil
	}
	ip, err := server.ValidateICEIP(v)
	if err != nil {
		return "", err
	}
	return ip.String(), nil
}

func normPort(v string) (string, error) {
	p, err := strconv.Atoi(v)
	if err != nil || p < 1 || p > 65535 {
		return "", fmt.Errorf("ポート番号は 1〜65535 の整数にしてください（%q）", v)
	}
	return strconv.Itoa(p), nil
}

func normRPID(v string) (string, error) {
	v = strings.TrimSuffix(v, ".")
	if v == "" || len(v) > 253 || v != strings.ToLower(v) || strings.ContainsAny(v, ":/ ") {
		return "", fmt.Errorf("RP ID は小文字の DNS 名にしてください（%q）", v)
	}
	return v, nil
}

func normRPName(v string) (string, error) {
	if v == "" || utf8.RuneCountInString(v) > MaxRPName || !utf8.ValidString(v) {
		return "", fmt.Errorf("RP の表示名は 1〜%d 文字にしてください", MaxRPName)
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return "", errors.New("RP の表示名に制御文字は使えません")
		}
	}
	return v, nil
}

func normAllowHost(v string) (string, error) {
	if err := server.ValidateAllowHost(v); err != nil {
		return "", err
	}
	return v, nil
}

func normPath(v string) (string, error) {
	if !filepath.IsAbs(v) || strings.ContainsAny(v, "\x00\n\r") {
		return "", fmt.Errorf("絶対パスで書いてください（%q）", v)
	}
	return filepath.Clean(v), nil
}

func normIdleTimeout(v string) (string, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return "", fmt.Errorf("時間の書き方が不正です（例 30m、90s）: %q", v)
	}
	if d != 0 && (d < server.MinIdleTimeout || d > MaxIdleTimeout) {
		return "", fmt.Errorf("無操作で切るまでの時間は 0（切らない）か %v〜%v にしてください（%v）", server.MinIdleTimeout, MaxIdleTimeout, d)
	}
	return d.String(), nil
}

func normIdleWarn(v string) (string, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return "", fmt.Errorf("時間の書き方が不正です（例 1m、30s）: %q", v)
	}
	if d <= 0 || d > MaxIdleTimeout {
		return "", fmt.Errorf("予告の時間は 0 より長く %v 以下にしてください（%v）", MaxIdleTimeout, d)
	}
	return d.String(), nil
}

func normBool(v string) (string, error) {
	b, err := strconv.ParseBool(v)
	if err != nil {
		return "", fmt.Errorf("true か false にしてください（%q）", v)
	}
	return strconv.FormatBool(b), nil
}

func enum(choices ...string) func(string) (string, error) {
	return func(v string) (string, error) {
		for _, c := range choices {
			if v == c {
				return v, nil
			}
		}
		return "", fmt.Errorf("%s のどれかにしてください（%q）", strings.Join(choices, "・"), v)
	}
}

// ValidateValue は 1 つの項目の値を確かめる（起動のときの確認）。
func ValidateValue(key, v string) error {
	it := itemByKey[key]
	if it == nil {
		return fmt.Errorf("知らない項目 %q", key)
	}
	_, err := it.norm(v)
	return err
}
