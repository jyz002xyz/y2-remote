package tlscert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// pair は自己署名の証明書と鍵（PEM）。serial で区別する。
type pair struct {
	cert, key []byte
	serial    int64
}

func genPair(t *testing.T, serial int64, notAfter time.Time) pair {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "*.rd.example.test"},
		DNSNames:     []string{"*.rd.example.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pair{
		cert:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		key:    pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd}),
		serial: serial,
	}
}

// replace は 証明書を更新する仕組みと同じく、同じディレクトリ内の一時ファイルからの rename で置き換える。
func replace(t *testing.T, path string, data []byte) {
	t.Helper()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		t.Fatal(err)
	}
}

type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func setup(t *testing.T, p pair) (*Reloader, string, string, *logBuf) {
	t.Helper()
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	replace(t, kp, p.key)
	replace(t, cp, p.cert)
	logs := &logBuf{}
	r, err := New(cp, kp, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.interval = 0 // テストでは毎回確かめる
	return r, cp, kp, logs
}

func serialOf(t *testing.T, r *Reloader) int64 {
	t.Helper()
	c, err := r.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || c == nil {
		t.Fatalf("証明書がありません: %v", err)
	}
	return c.Leaf.SerialNumber.Int64()
}

// 更新（鍵 → 証明書の順の rename）を検知して、再起動なしで新しい組を使う
func TestReloadOnUpdate(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	b := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	r, cp, kp, logs := setup(t, a)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("起動時は 1 のはず: %d", s)
	}
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("変化がなければ同じ組のはず: %d", s)
	}
	// 鍵だけ先に置き換わった状態（組が食い違う）。古い組を使い続ける
	replace(t, kp, b.key)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("組が食い違う間は古い組のはず: %d", s)
	}
	if !strings.Contains(logs.String(), "古い証明書を使い続けます") {
		t.Fatalf("警告が出ていません: %s", logs)
	}
	// 同じ原因の警告は繰り返さない
	n := strings.Count(logs.String(), "level=WARN")
	serialOf(t, r)
	if m := strings.Count(logs.String(), "level=WARN"); m != n {
		t.Fatalf("同じ原因で警告が繰り返されました: %d → %d", n, m)
	}
	// 証明書も置き換わったら新しい組
	replace(t, cp, b.cert)
	if s := serialOf(t, r); s != 2 {
		t.Fatalf("更新後は 2 のはず: %d", s)
	}
	if !strings.Contains(logs.String(), "証明書を読み直しました") {
		t.Fatalf("読み直しの記録がありません: %s", logs)
	}
}

// 読み込みに失敗した（壊れた・消えた・期限切れの）場合は古い組を使い続ける
func TestReloadFailureKeepsOld(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	r, cp, kp, logs := setup(t, a)

	replace(t, cp, []byte("壊れた証明書"))
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("壊れた証明書では古い組のはず: %d", s)
	}
	if err := os.Remove(cp); err != nil {
		t.Fatal(err)
	}
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("ファイルがなくても古い組のはず: %d", s)
	}
	expired := genPair(t, 3, time.Now().Add(-time.Minute))
	replace(t, kp, expired.key)
	replace(t, cp, expired.cert)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("期限切れの証明書では古い組のはず: %d", s)
	}
	if !strings.Contains(logs.String(), "期限が切れています") {
		t.Fatalf("期限切れの警告がありません: %s", logs)
	}
	// 直れば読み直す
	b := genPair(t, 4, time.Now().Add(90*24*time.Hour))
	replace(t, kp, b.key)
	replace(t, cp, b.cert)
	if s := serialOf(t, r); s != 4 {
		t.Fatalf("直ったら新しい組のはず: %d", s)
	}
}

// 確認は interval ごと（ハンドシェイクのたびにファイルを読まない）
func TestCheckInterval(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	b := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	r, cp, kp, _ := setup(t, a)
	now := time.Now()
	r.interval = time.Second
	r.now = func() time.Time { return now }
	r.lastCheck = now
	replace(t, kp, b.key)
	replace(t, cp, b.cert)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("間隔内は確かめないはず: %d", s)
	}
	now = now.Add(time.Second)
	if s := serialOf(t, r); s != 2 {
		t.Fatalf("間隔を過ぎたら読み直すはず: %d", s)
	}
}

// 起動時に読めない証明書は、原因が分かるエラーで拒否する
func TestNewRejectsUnreadable(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	other := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	log := slog.New(slog.DiscardHandler)

	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "証明書の発行が済んでいるか") {
		t.Fatalf("ファイルがないときの説明がありません: %v", err)
	}
	replace(t, cp, a.cert)
	replace(t, kp, other.key)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "組を使えません") {
		t.Fatalf("組の食い違いの説明がありません: %v", err)
	}
	expired := genPair(t, 3, time.Now().Add(-time.Minute))
	replace(t, cp, expired.cert)
	replace(t, kp, expired.key)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "期限が切れています") {
		t.Fatalf("期限切れの説明がありません: %v", err)
	}
	replace(t, cp, a.cert)
	replace(t, kp, a.key)
	if os.Geteuid() == 0 {
		t.Skip("root では権限の確認ができない")
	}
	if err := os.Chmod(kp, 0); err != nil {
		t.Fatal(err)
	}
	_, err := New(cp, kp, log)
	if err == nil || !strings.Contains(err.Error(), Group+" グループに所属しているか") {
		t.Fatalf("権限がないときの説明がありません: %v", err)
	}
	if err := os.Chmod(kp, 0o640); err != nil {
		t.Fatal(err)
	}
	// ディレクトリに入れない場合も同じ説明
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), Group) {
		t.Fatalf("ディレクトリに入れないときの説明がありません: %v", err)
	}
}

func TestUncovered(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(time.Hour))
	c, err := Load(writePair(t, a))
	if err != nil {
		t.Fatal(err)
	}
	got := Uncovered(c, []string{"host1.rd.example.test", "rd.example.test", "a.b.rd.example.test"})
	if strings.Join(got, ",") != "rd.example.test,a.b.rd.example.test" {
		t.Fatalf("ワイルドカードは 1 ラベルだけを対象にするはず: %v", got)
	}
}

func writePair(t *testing.T, p pair) (string, string, time.Time) {
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	replace(t, cp, p.cert)
	replace(t, kp, p.key)
	return cp, kp, time.Now()
}
