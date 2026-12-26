package auth

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
)

const floodOrigin = "https://host1.rd.example.net:8443"

// floodService returns a service with per-source limits, one passkey and an audit log.
func floodService(t *testing.T) (s *Service, key *ecdsa.PrivateKey, auditPath string) {
	t.Helper()
	store, err := OpenStore(t.TempDir(), "rd.example.net")
	if err != nil {
		t.Fatal(err)
	}
	auditPath = filepath.Join(t.TempDir(), "audit.log")
	a, err := audit.Open(auditPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	s, err = NewService(Config{RPID: "rd.example.net", RPName: "t", Origins: []string{floodOrigin}, PerSourceLimit: true}, store, a, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes() // 4, x, y
	if err != nil {
		t.Fatal(err)
	}
	cose := []byte{0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20} // EC2, ES256, P-256
	cose = append(cose, point[1:33]...)
	cose = append(cose, 0x22, 0x58, 0x20)
	cose = append(cose, point[33:]...)
	if err := store.Add(Record{Credential: webauthn.Credential{ID: []byte("credential-1"), PublicKey: cose}, Label: "phone", Admin: true, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	return s, key, auditPath
}

func postFrom(s *Service, remote, path, body string) *httptest.ResponseRecorder {
	mux := http.NewServeMux()
	s.Register(mux)
	r := httptest.NewRequest("POST", path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", floodOrigin)
	r.RemoteAddr = remote
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// login logs in from remote as an authenticator holding key does, and returns the status code.
func login(t *testing.T, s *Service, key *ecdsa.PrivateKey, remote string) int {
	t.Helper()
	w := postFrom(s, remote, "/api/login/begin", `{}`)
	var begin struct {
		Ceremony string `json:"ceremony"`
		Options  struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		} `json:"options"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &begin); err != nil || w.Code != 200 {
		t.Fatalf("login begin: %d %v", w.Code, err)
	}
	client := fmt.Sprintf(`{"type":"webauthn.get","challenge":%q,"origin":%q}`, begin.Options.PublicKey.Challenge, floodOrigin)
	rp, ch := sha256.Sum256([]byte("rd.example.net")), sha256.Sum256([]byte(client))
	data := append(rp[:], 0x05, 0, 0, 0, 0) // user present and verified, no counter
	digest := sha256.Sum256(append(bytes.Clone(data), ch[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding.EncodeToString
	id := b64([]byte("credential-1"))
	body, err := json.Marshal(map[string]any{"ceremony": begin.Ceremony, "credential": map[string]any{
		"id": id, "rawId": id, "type": "public-key",
		"response": map[string]any{"clientDataJSON": b64([]byte(client)), "authenticatorData": b64(data), "signature": b64(sig), "userHandle": b64(s.Store.UserID())},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return postFrom(s, remote, "/api/login/finish", string(body)).Code
}

func auditEvents(t *testing.T, path string) (count map[string]int, omitted int) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	count = map[string]int{}
	for l := range strings.Lines(string(b)) {
		var e struct {
			Event string `json:"event"`
			Count int    `json:"count"`
		}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatal(err)
		}
		count[e.Event]++
		if e.Event == "failures_omitted" {
			omitted += e.Count
		}
	}
	return count, omitted
}

// While any number of sources send failures, the owner logs in, from another source and also from a locked out one; the
// table of sources and the audit log stay small; every login is in the audit log, and so is the number of failures
func TestFailureFlood(t *testing.T) {
	s, key, path := floodService(t)
	const bad = `{"ceremony":"forged","credential":{}}`
	failures := 0
	flood := func(n int) {
		for i := range n {
			for range 7 {
				postFrom(s, fmt.Sprintf("[2001:db8:%x:%x::1]:1000", i>>8, i&0xff), "/api/login/finish", bad)
				failures++
			}
		}
	}
	flood(maxSources + 200)
	if n := len(s.Limiter.m); n > maxSources+1 {
		t.Fatalf("%d sources are remembered", n)
	}
	for range MaxFailures + 1 {
		postFrom(s, "100.64.0.9:1000", "/api/login/finish", bad)
		failures++
	}
	if ok, _ := s.Limiter.Allowed(OtherKey); ok {
		t.Fatal("the shared counter should be locked out")
	}
	for _, from := range []string{"100.64.0.1:2000", "100.64.0.9:2000", "[2001:db8:0:1::5]:2000"} {
		if c := login(t, s, key, from); c != 200 {
			t.Fatalf("login from %s during the flood: %d", from, c)
		}
	}
	// Deleting a passkey and the like are written directly as well, not through the limit
	s.FlushFailures()
	ev, omitted := auditEvents(t, path)
	if ev["login_success"] != 3 {
		t.Fatalf("logins in the audit log: %d", ev["login_success"])
	}
	lines := 0
	for _, n := range ev {
		lines += n
	}
	if lines > failureLogBurst+10 {
		t.Fatalf("%d lines in the audit log", lines)
	}
	if got := ev["login_failure"] + omitted; got != failures {
		t.Fatalf("%d failures are accounted for, want %d (%v)", got, failures, ev)
	}
}

// The report about omitted failures names the sources with the most
func TestFailureLogReport(t *testing.T) {
	var total, sources int
	var most map[string]int
	f := newFailureLog(func(n, s int, m map[string]int) { total, sources, most = n, s, m })
	for f.allow("early", 1) {
	}
	for i := range 7 {
		for range i + 1 {
			f.allow(fmt.Sprintf("s%d", i), 1)
		}
	}
	f.flush(map[string]int{"s0": 10})
	want := map[string]int{"s0": 11, "s6": 7, "s5": 6, "s4": 5, "s3": 4}
	if total != 1+28+10 || sources != 8 || !maps.Equal(most, want) {
		t.Fatalf("total %d, sources %d, most %v", total, sources, most)
	}
	total = 0
	if f.flush(nil); total != 0 {
		t.Fatal("reported twice")
	}
}

// Sources are forgotten once their failures no longer matter, so that new ones are counted separately again
func TestLimiterForgetsOldSources(t *testing.T) {
	l := NewLimiter()
	now := time.Unix(1_000_000, 0)
	l.now = func() time.Time { return now }
	for i := range maxSources {
		l.Fail(l.Key(fmt.Sprint("a", i)))
	}
	if k := l.Key("new"); k != OtherKey {
		t.Fatalf("with a full table: %q", k)
	}
	if k := l.Key("a0"); k != "a0" {
		t.Fatalf("a known source: %q", k)
	}
	now = now.Add(FailureWindow + time.Second)
	if k := l.Key("new"); k != "new" || len(l.m) != 1 {
		t.Fatalf("after the window: %q, %d sources", k, len(l.m))
	}
}
