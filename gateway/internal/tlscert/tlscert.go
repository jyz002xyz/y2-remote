// Package tlscert は、ゲートウェイが直接 TLS で待ち受けるときの証明書と秘密鍵を読み、
// ファイルの更新を検知して再起動なしで読み直す（docs/ARCHITECTURE.md）。
//
// 証明書の取得と更新は別の仕組み（lego・certbot・tailscale cert など。docs/CONFIGURATION.md）が行い、ゲートウェイは読むだけ。
// 更新は同じディレクトリ内での rename による置き換えで、鍵 → 証明書の順に行われる。
// そのため、更新の途中では鍵と証明書の組が一時的に食い違うことがある。読み直しに失敗したとき
// （読めない・解釈できない・組が食い違う・期限切れ）は、古い組を使い続けて警告を出す。
package tlscert

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

// 既定の置き場所（証明書を発行する仕組みとの取り決め）
const (
	DefaultDir  = "/etc/y2-remote/tls"
	DefaultCert = DefaultDir + "/fullchain.pem"
	DefaultKey  = DefaultDir + "/privkey.pem"
	// Group は秘密鍵を読めるグループ。ゲートウェイを動かすユーザーはこのグループに所属する
	Group = "y2-remote-tls"
)

// CheckInterval は、TLS のハンドシェイク時にファイルの更新を確かめる最短の間隔。
const CheckInterval = time.Second

// Load は証明書と秘密鍵を読み、組が一致し期限内であることを確かめる。
// 失敗の原因（権限・ファイルなし・組の食い違い・期限切れ）が分かるエラーを返す。
func Load(certPath, keyPath string, now time.Time) (*tls.Certificate, error) {
	certPEM, err := readFile("証明書", certPath)
	if err != nil {
		return nil, err
	}
	keyPEM, err := readFile("秘密鍵", keyPath)
	if err != nil {
		return nil, err
	}
	c, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("証明書 %s と秘密鍵 %s の組を使えません（更新の途中で食い違っているか、形式が不正です）: %w", certPath, keyPath, err)
	}
	if c.Leaf == nil {
		if c.Leaf, err = x509.ParseCertificate(c.Certificate[0]); err != nil {
			return nil, fmt.Errorf("証明書 %s を解釈できません: %w", certPath, err)
		}
	}
	if now.After(c.Leaf.NotAfter) {
		return nil, fmt.Errorf("証明書 %s の期限が切れています（%s）。証明書の自動更新の仕組みを確認してください", certPath, c.Leaf.NotAfter.Local().Format(time.DateTime))
	}
	if now.Before(c.Leaf.NotBefore) {
		return nil, fmt.Errorf("証明書 %s はまだ有効になっていません（%s から）", certPath, c.Leaf.NotBefore.Local().Format(time.DateTime))
	}
	return &c, nil
}

func readFile(what, path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		return b, nil
	case errors.Is(err, fs.ErrPermission):
		return nil, fmt.Errorf("%s %s を読む権限がありません。ゲートウェイを動かすユーザーが %s グループに所属しているか（追加した後にログインし直したか）、ディレクトリとファイルの権限を確認してください: %w", what, path, Group, err)
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%s %s がありません。証明書の発行が済んでいるか、パス（-tls-cert / -tls-key）が正しいかを確認してください: %w", what, path, err)
	default:
		return nil, fmt.Errorf("%s %s を読めません: %w", what, path, err)
	}
}

// stamp はファイルの同一性（rename による置き換えを検知するため inode も見る）と更新時刻・大きさ。
type stamp struct {
	cert, key os.FileInfo
}

func statPair(certPath, keyPath string) (stamp, error) {
	c, err := os.Stat(certPath)
	if err != nil {
		return stamp{}, err
	}
	k, err := os.Stat(keyPath)
	if err != nil {
		return stamp{}, err
	}
	return stamp{c, k}, nil
}

func sameFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}

func (s stamp) equal(o stamp) bool { return sameFile(s.cert, o.cert) && sameFile(s.key, o.key) }

// Reloader は現在の証明書を持ち、更新されていれば読み直す。tls.Config.GetCertificate に渡す。
type Reloader struct {
	certPath, keyPath string
	log               *slog.Logger
	interval          time.Duration
	now               func() time.Time

	mu        sync.Mutex
	cur       *tls.Certificate
	curStamp  stamp
	lastCheck time.Time
	warned    string // 最後に出した警告（同じ原因の警告を繰り返さない）
}

// New は起動時に証明書を読む。読めなければ原因が分かるエラーを返す（呼び出し側は起動を拒否する）。
func New(certPath, keyPath string, log *slog.Logger) (*Reloader, error) {
	r := &Reloader{certPath: certPath, keyPath: keyPath, log: log, interval: CheckInterval, now: time.Now}
	st, err := statPair(certPath, keyPath)
	if err != nil {
		// stat の失敗も Load と同じ文面で説明する
		if _, lerr := Load(certPath, keyPath, r.now()); lerr != nil {
			return nil, lerr
		}
		return nil, err
	}
	c, err := Load(certPath, keyPath, r.now())
	if err != nil {
		return nil, err
	}
	r.cur, r.curStamp, r.lastCheck = c, st, r.now()
	if st.key.Mode().Perm()&0o004 != 0 {
		log.Warn("秘密鍵が誰でも読める権限になっています（取り決めは 0640、グループ "+Group+"）", "path", keyPath, "mode", st.key.Mode().Perm().String())
	}
	return r, nil
}

// Current は現在使っている証明書を返す。
func (r *Reloader) Current() *tls.Certificate {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

// GetCertificate は tls.Config.GetCertificate 用。必要なら読み直してから現在の証明書を返す。
func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	r.Check()
	return r.Current(), nil
}

// Check は前回の確認から interval 以上たっていれば、ファイルの更新を確かめて読み直す。
// 失敗したときは古い組を使い続け、同じ原因では 1 回だけ警告する。
func (r *Reloader) Check() {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if now.Sub(r.lastCheck) < r.interval {
		return
	}
	r.lastCheck = now
	st, err := statPair(r.certPath, r.keyPath)
	if err != nil {
		r.warnOnce("証明書のファイルを確認できません。古い証明書を使い続けます", err)
		return
	}
	if st.equal(r.curStamp) {
		r.warned = ""
		return
	}
	c, err := Load(r.certPath, r.keyPath, now)
	if err != nil {
		r.warnOnce("更新された証明書を使えません。古い証明書を使い続けます（更新の途中なら、次の確認で読み直します）", err)
		return
	}
	r.cur, r.curStamp, r.warned = c, st, ""
	r.log.Info("証明書を読み直しました", Describe(c)...)
}

func (r *Reloader) warnOnce(msg string, err error) {
	key := msg + err.Error()
	if r.warned == key {
		return
	}
	r.warned = key
	r.log.Warn(msg, "err", err, "cert", r.certPath, "key", r.keyPath)
}

// Describe はログ用に証明書の名前と期限を返す。
func Describe(c *tls.Certificate) []any {
	if c == nil || c.Leaf == nil {
		return nil
	}
	return []any{"names", strings.Join(c.Leaf.DNSNames, ","), "not_after", c.Leaf.NotAfter.Local().Format(time.DateTime)}
}

// Uncovered は、証明書が対象にしない名前を返す（*.rd.example.net は host1.rd.example.net を含む）。
func Uncovered(c *tls.Certificate, hosts []string) []string {
	var out []string
	for _, h := range hosts {
		if c == nil || c.Leaf == nil || c.Leaf.VerifyHostname(h) != nil {
			out = append(out, h)
		}
	}
	return out
}
