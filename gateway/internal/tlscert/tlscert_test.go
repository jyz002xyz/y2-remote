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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// pair is a self-signed certificate and key (PEM), distinguished by serial.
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

// replace replaces the file by rename from a temporary file in the same directory, like the certificate renewal mechanism.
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
	r.interval = 0 // check every time in tests
	return r, cp, kp, logs
}

func serialOf(t *testing.T, r *Reloader) int64 {
	t.Helper()
	c, err := r.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil || c == nil {
		t.Fatalf("no certificate: %v", err)
	}
	return c.Leaf.SerialNumber.Int64()
}

// Detects an update (rename of key, then certificate) and uses the new pair without a restart
func TestReloadOnUpdate(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	b := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	r, cp, kp, logs := setup(t, a)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want 1 at startup: %d", s)
	}
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want the same pair when nothing changed: %d", s)
	}
	// Only the key has been replaced so far (mismatched pair). Keep using the old pair
	replace(t, kp, b.key)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want the old pair while the pair is mismatched: %d", s)
	}
	if !strings.Contains(logs.String(), "keeping the old certificate") {
		t.Fatalf("no warning logged: %s", logs)
	}
	// Do not repeat a warning with the same cause
	n := strings.Count(logs.String(), "level=WARN")
	serialOf(t, r)
	if m := strings.Count(logs.String(), "level=WARN"); m != n {
		t.Fatalf("warning repeated for the same cause: %d -> %d", n, m)
	}
	// Once the certificate is replaced too, use the new pair
	replace(t, cp, b.cert)
	if s := serialOf(t, r); s != 2 {
		t.Fatalf("want 2 after the update: %d", s)
	}
	if !strings.Contains(logs.String(), "certificate reloaded") {
		t.Fatalf("no reload logged: %s", logs)
	}
}

// When loading fails (broken, removed, expired), keep using the old pair
func TestReloadFailureKeepsOld(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	r, cp, kp, logs := setup(t, a)

	replace(t, cp, []byte("broken certificate"))
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want the old pair with a broken certificate: %d", s)
	}
	if err := os.Remove(cp); err != nil {
		t.Fatal(err)
	}
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want the old pair even without the file: %d", s)
	}
	expired := genPair(t, 3, time.Now().Add(-time.Minute))
	replace(t, kp, expired.key)
	replace(t, cp, expired.cert)
	if s := serialOf(t, r); s != 1 {
		t.Fatalf("want the old pair with an expired certificate: %d", s)
	}
	if !strings.Contains(logs.String(), "has expired") {
		t.Fatalf("no expiry warning: %s", logs)
	}
	// Reload once fixed
	b := genPair(t, 4, time.Now().Add(90*24*time.Hour))
	replace(t, kp, b.key)
	replace(t, cp, b.cert)
	if s := serialOf(t, r); s != 4 {
		t.Fatalf("want the new pair once fixed: %d", s)
	}
}

// A replacement is noticed by the file's identity alone, when the modification time and the size stay the same
func TestReloadSameTimeAndSize(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	b := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	pad := func(p, q []byte) []byte { // to the length of the longer one (text after a PEM block is ignored)
		return append(p, bytes.Repeat([]byte("\n"), max(len(p), len(q))-len(p))...)
	}
	a.cert, b.cert = pad(a.cert, b.cert), pad(b.cert, a.cert)
	a.key, b.key = pad(a.key, b.key), pad(b.key, a.key)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	put := func(p pair) {
		t.Helper()
		replace(t, kp, p.key)
		replace(t, cp, p.cert)
		for _, f := range []string{kp, cp} {
			if err := os.Chtimes(f, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	put(a)
	r, err := New(cp, kp, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	r.interval = 0
	put(b)
	st, err := statPair(cp, kp)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range [][2]os.FileInfo{{r.curStamp.cert, st.cert}, {r.curStamp.key, st.key}} {
		if !f[0].ModTime().Equal(f[1].ModTime()) || f[0].Size() != f[1].Size() {
			t.Fatal("the test's files differ in time or size")
		}
	}
	if s := serialOf(t, r); s != 2 {
		t.Fatalf("want the new pair: %d", s)
	}
}

// Checks happen once per interval (files are not read on every handshake)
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
		t.Fatalf("should not check within the interval: %d", s)
	}
	now = now.Add(time.Second)
	if s := serialOf(t, r); s != 2 {
		t.Fatalf("should reload after the interval: %d", s)
	}
}

// A certificate that cannot be read at startup is rejected with an error explaining the cause
func TestNewRejectsUnreadable(t *testing.T) {
	a := genPair(t, 1, time.Now().Add(90*24*time.Hour))
	other := genPair(t, 2, time.Now().Add(90*24*time.Hour))
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	log := slog.New(slog.DiscardHandler)

	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "check that the certificate has been issued") {
		t.Fatalf("no explanation for a missing file: %v", err)
	}
	replace(t, cp, a.cert)
	replace(t, kp, other.key)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "as a pair") {
		t.Fatalf("no explanation for a mismatched pair: %v", err)
	}
	expired := genPair(t, 3, time.Now().Add(-time.Minute))
	replace(t, cp, expired.cert)
	replace(t, kp, expired.key)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), "has expired") {
		t.Fatalf("no explanation for an expired certificate: %v", err)
	}
	replace(t, cp, a.cert)
	replace(t, kp, a.key)
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("permission checks do not work as root, and need Unix modes")
	}
	if err := os.Chmod(kp, 0); err != nil {
		t.Fatal(err)
	}
	_, err := New(cp, kp, log)
	if err == nil || !strings.Contains(err.Error(), "belongs to the "+Group+" group") {
		t.Fatalf("no explanation for missing permission: %v", err)
	}
	if err := os.Chmod(kp, 0o640); err != nil {
		t.Fatal(err)
	}
	// Same explanation when the directory cannot be entered
	if err := os.Chmod(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if _, err := New(cp, kp, log); err == nil || !strings.Contains(err.Error(), Group) {
		t.Fatalf("no explanation when the directory cannot be entered: %v", err)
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
		t.Fatalf("a wildcard should cover exactly one label: %v", got)
	}
}

func writePair(t *testing.T, p pair) (string, string, time.Time) {
	dir := t.TempDir()
	cp, kp := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	replace(t, cp, p.cert)
	replace(t, kp, p.key)
	return cp, kp, time.Now()
}
