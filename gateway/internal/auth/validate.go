package auth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"unicode/utf8"
)

// ValidateDNSName は小文字の DNS 名（ポート・IP・ワイルドカード不可）であることを確認する。
// minLabels はラベル数の下限（FQDN を求めるなら 2）。
func ValidateDNSName(h string, minLabels int) error {
	if len(h) == 0 || len(h) > 253 || net.ParseIP(h) != nil {
		return fmt.Errorf("%q は DNS 名ではありません", h)
	}
	labels := strings.Split(h, ".")
	if len(labels) < minLabels {
		return fmt.Errorf("%q は FQDN ではありません", h)
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("%q は DNS 名として不正です", h)
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("%q は DNS 名として不正です（小文字英数字とハイフンのみ、ポートは不可）", h)
			}
		}
	}
	return nil
}

// ValidateRPID は RP ID の書式を確認する。localhost か、2 ラベル以上の小文字 DNS 名。
// ファイル名にも使うため、この書式以外（スラッシュ等）は通さない。
func ValidateRPID(rpID string) error {
	if rpID == "localhost" {
		return nil
	}
	if err := ValidateDNSName(rpID, 2); err != nil {
		return fmt.Errorf("RP ID: %w", err)
	}
	return nil
}

// ValidateLabel は資格情報のラベル（1〜64 文字、制御文字なし）を確認する。
func ValidateLabel(s string) error {
	if s == "" || utf8.RuneCountInString(s) > 64 || !utf8.ValidString(s) {
		return errors.New("ラベルは 1〜64 文字で指定してください")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return errors.New("ラベルに制御文字は使えません")
		}
	}
	return nil
}

// OriginParams は許可 Origin を決めるための待ち受け設定。
type OriginParams struct {
	RPID       string
	ListenPort int
	Loopback   bool     // -listen がループバック
	TLS        bool     // ゲートウェイ自身が TLS で待ち受ける
	AllowHosts []string // -allow-host（ポートなしの名前）
}

// AllowedOrigins は WebAuthn とシグナリングで受け付ける Origin を決める。
//
//   - RP ID が localhost：http://localhost:<port>（TLS 待ち受けなら https）。ループバック待ち受けに限る
//   - それ以外：-allow-host の各名前について https://<名前>。
//     serve 構成（ループバックで平文待ち受け、TLS は tailscale serve が 443 で終端）ではポートなし。
//     ゲートウェイ自身が TLS で待ち受ける場合はそのポート（443 以外なら https://<名前>:<port>）
//
// どの Origin のホストも RP ID と一致するかそのサブドメインでなければエラー（起動拒否）。
func AllowedOrigins(p OriginParams) ([]string, error) {
	if err := ValidateRPID(p.RPID); err != nil {
		return nil, err
	}
	var origins []string
	if p.RPID == "localhost" {
		if !p.Loopback {
			return nil, errors.New("RP ID localhost はループバックで待ち受けるときだけ使えます")
		}
		scheme := "http"
		if p.TLS {
			scheme = "https"
		}
		origins = append(origins, fmt.Sprintf("%s://localhost:%d", scheme, p.ListenPort))
	} else {
		if len(p.AllowHosts) == 0 {
			return nil, fmt.Errorf("RP ID %q に対応する -allow-host がありません", p.RPID)
		}
		for _, h := range p.AllowHosts {
			o := "https://" + h
			if p.TLS && p.ListenPort != 443 {
				o = fmt.Sprintf("https://%s:%d", h, p.ListenPort)
			}
			origins = append(origins, o)
		}
	}
	for _, o := range origins {
		u, err := url.Parse(o)
		if err != nil {
			return nil, err
		}
		h := u.Hostname()
		if h != p.RPID && !strings.HasSuffix(h, "."+p.RPID) {
			return nil, fmt.Errorf("RP ID %q は許可 Origin %s のホストと一致せず、その親ドメインでもありません", p.RPID, o)
		}
	}
	return origins, nil
}
