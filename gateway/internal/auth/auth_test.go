package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
)

func perm(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func rec(id string, admin bool) Record {
	return Record{Credential: webauthn.Credential{ID: []byte(id), PublicKey: []byte("pk-" + id)}, Label: id, Admin: admin}
}

// ---- Credential store ----

func TestStoreSeparatedByRPIDAndPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "y2-remote", "credentials")
	a, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	b, err := OpenStore(dir, "host1.tailnet-example.ts.net")
	if err != nil {
		t.Fatal(err)
	}
	if a.Path() == b.Path() || filepath.Base(b.Path()) != "host1.tailnet-example.ts.net.json" {
		t.Fatalf("files are not separated per RP ID: %s %s", a.Path(), b.Path())
	}
	if bytes.Equal(a.UserID(), b.UserID()) {
		t.Fatal("the user handle should also differ per RP ID")
	}
	if err := a.Add(rec("security-key", true)); err != nil {
		t.Fatal(err)
	}
	if len(b.Records()) != 0 {
		t.Fatal("credentials leaked into the store of another RP ID")
	}
	if runtime.GOOS != "windows" { // Windows: private DACLs, tested in ipc/safefile
		if p := perm(t, dir); p != 0o700 {
			t.Fatalf("directory is %o, want 0700", p)
		}
		if p := perm(t, a.Path()); p != 0o600 {
			t.Fatalf("file is %o, want 0600", p)
		}
	}

	// Contents and user handle survive reopening
	a2, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a2.UserID(), a.UserID()) || len(a2.Records()) != 1 || !a2.Records()[0].Admin {
		t.Fatalf("contents changed after reloading: %+v", a2.Records())
	}
}

func TestStoreFixesLoosePermissionsAndRejectsSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes; the Windows equivalents (DACLs, reparse points) are tested in ipc/safefile")
	}
	dir := filepath.Join(t.TempDir(), "cred")
	s, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir, "localhost"); err != nil {
		t.Fatal(err)
	}
	if perm(t, s.Path()) != 0o600 || perm(t, dir) != 0o700 {
		t.Fatal("loose permissions were not fixed")
	}
	// Symbolic links are rejected
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "example.com.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir, "example.com"); err == nil {
		t.Fatal("a symlinked credential file should be rejected")
	}
}

// Rewrites use a temporary file + rename (no temporary file is left behind and the inode changes)
func TestStoreAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(s.Path())
	// On Windows os.Stat reads the file ID lazily, from the path, on the first SameFile; read it now, before the rename
	_ = os.SameFile(before, before)
	if err := s.Add(rec("a", true)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(s.Path())
	if os.SameFile(before, after) {
		t.Fatal("the file was not replaced by rename")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("temporary file left behind: %v", ents)
	}
	var v storeFile
	b, _ := os.ReadFile(s.Path())
	if err := json.Unmarshal(b, &v); err != nil || len(v.Credentials) != 1 {
		t.Fatalf("invalid contents: %v", err)
	}
	// When writing is impossible (directory made read-only), the call fails and the in-memory contents stay unchanged.
	// root ignores directory permissions and can still write, so this check is skipped as root (e.g. CI containers)
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Log("running as root or on Windows (no directory mode bits); skipping the unwritable-directory check")
		return
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := s.Add(rec("b", false)); err == nil {
		t.Fatal("succeeded in an unwritable directory")
	}
	if len(s.Records()) != 1 {
		t.Fatal("the failed addition remained in memory")
	}
	b2, _ := os.ReadFile(s.Path())
	if !bytes.Equal(b, b2) {
		t.Fatal("the failed write changed the original file")
	}
}

func TestStoreLastAdminCannotBeDeleted(t *testing.T) {
	s, err := OpenStore(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Record{rec("admin1", true), rec("user1", false)} {
		if err := s.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Add(rec("admin1", false)); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicates should be rejected: %v", err)
	}
	if _, err := s.Delete([]byte("admin1")); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("the last admin should not be deletable: %v", err)
	}
	if err := s.Add(rec("admin2", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete([]byte("admin1")); err != nil {
		t.Fatalf("deletion should succeed with two admins: %v", err)
	}
	if _, err := s.Delete([]byte("admin2")); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("the remaining last admin should not be deletable: %v", err)
	}
	if _, err := s.Delete([]byte("user1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete([]byte("nobody")); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// A signature counter regression is only a warning and is not rejected. The stored counter is not lowered
func TestStoreSignCountRegression(t *testing.T) {
	s, _ := OpenStore(t.TempDir(), "localhost")
	r := rec("k", true)
	r.Credential.Authenticator.SignCount = 10
	_ = s.Add(r)
	c := r.Credential
	c.Authenticator.SignCount = 3
	c.Authenticator.CloneWarning = true
	regressed, err := s.UpdateAfterLogin(&c)
	if err != nil || !regressed {
		t.Fatalf("regressed=%v err=%v", regressed, err)
	}
	got, _ := s.Get([]byte("k"))
	if got.Credential.Authenticator.SignCount != 10 || got.LastUsedAt.IsZero() {
		t.Fatalf("stored: %+v", got.Credential.Authenticator)
	}
	c.Authenticator.SignCount, c.Authenticator.CloneWarning = 11, false
	if regressed, _ := s.UpdateAfterLogin(&c); regressed {
		t.Fatal("an increase is not a regression")
	}
	if got, _ := s.Get([]byte("k")); got.Credential.Authenticator.SignCount != 11 {
		t.Fatal("the counter was not updated")
	}
}

// ---- Enrollment tokens ----

// A token for the first passkey makes an administrator only if there is none when the enrollment completes, and only
// the newest one of this kind is valid
func TestEnrollFirst(t *testing.T) {
	s := testService(t, []string{"http://localhost:8443"})
	old, e, err := s.IssueEnroll(false, true, "")
	if err != nil || !e.Admin {
		t.Fatalf("the first one: %+v, %v", e, err)
	}
	other, _, _ := s.IssueEnroll(false, false, "")
	tok, _, _ := s.IssueEnroll(false, true, "")
	if _, ok := s.Tokens.Lookup(old); ok {
		t.Fatal("the earlier token is still valid")
	}
	for _, v := range []string{other, tok} {
		if _, ok := s.Tokens.Lookup(v); !ok {
			t.Fatal("a token that should be valid is not")
		}
	}
	first, _ := s.Tokens.Consume(tok)
	if first.Admin || !first.First {
		t.Fatalf("the token decides already: %+v", first)
	}
	for i, want := range []bool{true, false} { // both were issued before any passkey was registered
		admin, err := s.Store.add(Record{Credential: webauthn.Credential{ID: []byte{byte(i)}}}, true)
		if err != nil || admin != want || s.Store.Records()[i].Admin != want {
			t.Fatalf("passkey %d: admin %v, %v", i, admin, err)
		}
	}
	if _, e, _ = s.IssueEnroll(false, true, ""); e.Admin || s.makesAdmin(first) {
		t.Fatal("an administrator although there are passkeys")
	}
	if _, _, err = s.IssueEnroll(true, true, ""); err == nil {
		t.Fatal("admin and first together")
	}
}

func TestTokensOneTimeAndExpiry(t *testing.T) {
	tk := NewTokens()
	now := time.Unix(1_000_000, 0)
	tk.now = func() time.Time { return now }
	tok, e, err := tk.Issue(true, "iPhone")
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || e.Expires.Sub(now) != EnrollTokenTTL {
		t.Fatalf("token %q expires %v", tok, e.Expires)
	}
	if got, ok := tk.Lookup(tok); !ok || !got.Admin || got.Label != "iPhone" {
		t.Fatal("should be valid right after issuance")
	}
	if _, ok := tk.Lookup(tok); !ok {
		t.Fatal("Lookup does not consume")
	}
	if _, ok := tk.Consume(tok); !ok {
		t.Fatal("the first Consume should succeed")
	}
	if _, ok := tk.Consume(tok); ok {
		t.Fatal("reuse should be rejected")
	}
	if _, ok := tk.Lookup(tok); ok {
		t.Fatal("should be invalid after being consumed")
	}

	tok2, _, _ := tk.Issue(false, "")
	now = now.Add(EnrollTokenTTL - time.Second)
	if _, ok := tk.Lookup(tok2); !ok {
		t.Fatal("should be valid before expiry")
	}
	now = now.Add(time.Second)
	if _, ok := tk.Consume(tok2); ok {
		t.Fatal("expired tokens should be rejected")
	}
	if len(tk.list) != 0 {
		t.Fatal("expired tokens were not discarded")
	}
}

// Lookups use constant-time comparison (subtle.ConstantTimeCompare between SHA-256 hashes) and reject similar tokens
// or tokens of a different length
func TestTokensRejectSimilar(t *testing.T) {
	tk := NewTokens()
	tok, _, _ := tk.Issue(false, "")
	flip := []byte(tok)
	flip[len(flip)-1] ^= 1
	for _, bad := range []string{"", tok[:42], tok + "A", string(flip), strings.ToUpper(tok)} {
		if bad == tok {
			continue
		}
		if _, ok := tk.Lookup(bad); ok {
			t.Errorf("accepted %q", bad)
		}
	}
	// The token itself is not kept
	for _, e := range tk.list {
		if bytes.Contains(e.hash[:], []byte(tok)) {
			t.Fatal("the token is kept in plain text")
		}
	}
}

// ---- Sessions ----

func TestSessionsExpiry(t *testing.T) {
	ss := NewSessions()
	now := time.Unix(1_000_000, 0)
	ss.now = func() time.Time { return now }
	var revoked []string
	ss.OnRevoke = func(id string) { revoked = append(revoked, id) }

	s, _ := ss.New([]byte("c"), true)
	if len(s.ID) != 43 {
		t.Fatalf("the session ID should be base64url of 32 random bytes: %q", s.ID)
	}
	// Stays valid while used with idle gaps under 30 minutes (25 minutes x 28 = about 11.7 hours)
	for range 28 {
		now = now.Add(25 * time.Minute)
		if _, ok := ss.Get(s.ID); !ok {
			t.Fatalf("expired while in use (%v)", now)
		}
	}
	// Absolute lifetime of 12 hours
	now = time.Unix(1_000_000, 0).Add(SessionTTL)
	if _, ok := ss.Get(s.ID); ok {
		t.Fatal("should expire after 12 hours")
	}
	// Expires after 30 idle minutes
	now = time.Unix(2_000_000, 0)
	s2, _ := ss.New([]byte("c"), false)
	now = now.Add(SessionIdle)
	if _, ok := ss.Get(s2.ID); ok {
		t.Fatal("should expire after 30 minutes of inactivity")
	}
	if len(revoked) != 2 {
		t.Fatalf("revocation notifications: %v", revoked)
	}
}

func TestSessionsRevoke(t *testing.T) {
	ss := NewSessions()
	a, _ := ss.New([]byte("c1"), false)
	b, _ := ss.New([]byte("c1"), false)
	c, _ := ss.New([]byte("c2"), false)
	if !ss.Revoke(a.ID) || ss.Revoke(a.ID) {
		t.Fatal("logout revokes immediately and a second call does nothing")
	}
	if _, ok := ss.Get(a.ID); ok {
		t.Fatal("valid after revocation")
	}
	if n := ss.RevokeCredential([]byte("c1")); n != 1 {
		t.Fatalf("sessions revoked by credential deletion: %d", n)
	}
	if _, ok := ss.Get(b.ID); ok {
		t.Fatal("a session of the deleted credential is still valid")
	}
	if _, ok := ss.Get(c.ID); !ok {
		t.Fatal("sessions of other credentials should remain")
	}
}

func TestAdminFresh(t *testing.T) {
	ss := NewSessions()
	now := time.Unix(1_000_000, 0)
	ss.now = func() time.Time { return now }
	adm, _ := ss.New([]byte("a"), true)
	usr, _ := ss.New([]byte("u"), false)
	if !ss.AdminFresh(adm) || ss.AdminFresh(usr) {
		t.Fatal("admin operations are allowed only right after authenticating as admin")
	}
	now = now.Add(AdminReauthLimit + time.Second)
	adm, _ = ss.Get(adm.ID) // using the session does not update the authentication time
	if ss.AdminFresh(adm) {
		t.Fatal("re-authentication is required after 5 minutes")
	}
}

// ---- Failure limits ----

func TestLimiter(t *testing.T) {
	l := NewLimiter()
	now := time.Unix(1_000_000, 0)
	l.now = func() time.Time { return now }
	for i := 1; i < MaxFailures; i++ {
		if l.Fail("1.2.3.4") {
			t.Fatalf("locked out at failure %d", i)
		}
	}
	if !l.Fail("1.2.3.4") {
		t.Fatal("should lock out at the 5th failure")
	}
	if ok, wait := l.Allowed("1.2.3.4"); ok || wait != LockoutPeriod {
		t.Fatalf("should be locked out: %v %v", ok, wait)
	}
	if ok, _ := l.Allowed("5.6.7.8"); !ok {
		t.Fatal("other sources are not affected")
	}
	now = now.Add(LockoutPeriod)
	if ok, _ := l.Allowed("1.2.3.4"); !ok {
		t.Fatal("released after 5 minutes")
	}
	// A success restarts the count
	for range MaxFailures - 1 {
		l.Fail("x")
	}
	l.Success("x")
	if l.Fail("x") {
		t.Fatal("the count should restart after a success")
	}
}

// In the serve setup requests arrive from loopback, so headers are not trusted and one shared counter is used
func TestSourceKey(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:5555":        GlobalKey,
		"[::1]:5555":            GlobalKey,
		"100.100.10.20:4444":    "100.100.10.20",
		"[fd7a:115c:a1e0::1]:1": "fd7a:115c:a1e0::1",
		"garbage":               GlobalKey,
	} {
		if got := SourceKey(addr, netip.Prefix{}); got != want {
			t.Errorf("%s: %s want %s", addr, got, want)
		}
	}
	// Headers such as Tailscale-User-Login do not change how the source is determined
	req := httptest.NewRequest("POST", "/api/login/finish", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("Tailscale-User-Login", "alice@example.com")
	req.Header.Set("X-Forwarded-For", "100.1.2.3")
	if SourceKey(req.RemoteAddr, netip.Prefix{}) != GlobalKey {
		t.Fatal("headers must not be trusted")
	}
}

// ---- RP ID and Origin ----

func TestAllowedOrigins(t *testing.T) {
	const ts = "host1.tailnet-example.ts.net"
	ok := []struct {
		p    OriginParams
		want []string
	}{
		{OriginParams{RPID: "localhost", ListenPort: 8443, Loopback: true}, []string{"http://localhost:8443"}},
		{OriginParams{RPID: "localhost", ListenPort: 8443, Loopback: true, TLS: true}, []string{"https://localhost:8443"}},
		{OriginParams{RPID: ts, ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}}, []string{"https://" + ts}},
		{OriginParams{RPID: "tailnet-example.ts.net", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts, "b.tailnet-example.ts.net"}},
			[]string{"https://" + ts, "https://b.tailnet-example.ts.net"}},
		{OriginParams{RPID: ts, ListenPort: 443, TLS: true, AllowHosts: []string{ts}}, []string{"https://" + ts}},
		{OriginParams{RPID: ts, ListenPort: 8443, TLS: true, AllowHosts: []string{ts}}, []string{"https://" + ts + ":8443"}},
	}
	for _, c := range ok {
		got, err := AllowedOrigins(c.p)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: %v %v want %v", c.p, got, err, c.want)
		}
	}
	bad := []OriginParams{
		{RPID: "localhost", ListenPort: 8443, Loopback: false, TLS: true},                   // localhost only on loopback
		{RPID: ts, ListenPort: 8443, Loopback: true},                                        // no allowed host
		{RPID: ts, ListenPort: 8443, Loopback: true, AllowHosts: []string{"a.example.com"}}, // does not match
		{RPID: "ts.net.example", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},
		{RPID: "net", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},       // single label
		{RPID: "evil" + ts, ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}}, // a suffix, but not on a domain boundary
		{RPID: "HOST1.tailnet-example.ts.net", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},
	}
	for _, p := range bad {
		if got, err := AllowedOrigins(p); err == nil {
			t.Errorf("%+v should be rejected: %v", p, got)
		}
	}
}

// ---- HTTP (Secure attribute, admin operations) ----

func testService(t *testing.T, origins []string) *Service {
	t.Helper()
	store, err := OpenStore(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(Config{RPID: "localhost", RPName: "t", Origins: origins}, store, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSecureCookieConditions(t *testing.T) {
	const ts = "https://host1.tailnet-example.ts.net"
	s := testService(t, []string{ts})
	cases := []struct {
		name   string
		tls    bool
		origin string
		want   bool
	}{
		{"TLS listener", true, "", true},
		{"serve setup (allowed https Origin)", false, ts, true},
		{"http localhost", false, "http://localhost:8443", false},
		{"https but Origin not allowed", false, "https://evil.example", false},
		{"no Origin", false, "", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/api/login/finish", nil)
		if !c.tls {
			r.TLS = nil
		} else if r.TLS == nil {
			r = httptest.NewRequest("POST", "https://x/api/login/finish", nil)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := s.SecureCookie(r); got != c.want {
			t.Errorf("%s: %v want %v", c.name, got, c.want)
		}
	}
	// Reflected in the actual Set-Cookie as well
	r := httptest.NewRequest("POST", "/api/login/finish", nil)
	r.Header.Set("Origin", ts)
	w := httptest.NewRecorder()
	if err := s.Store.Add(rec("c", false)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startSession(w, r, []byte("c"), false); err != nil {
		t.Fatal(err)
	}
	sc := w.Result().Cookies()[0]
	if !sc.Secure || !sc.HttpOnly || sc.SameSite != http.SameSiteStrictMode || sc.Path != "/" || sc.MaxAge != int(SessionTTL.Seconds()) {
		t.Fatalf("cookie attributes: %+v", sc)
	}
}

func call(t *testing.T, s *Service, method, path, origin, cookie, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	s.Register(mux)
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
		if b, ok := testBindings.Load(cookie); ok {
			r.Header.Set(BindingHeader, b.(string))
		}
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

// testBindings maps a session ID issued by newSession to its binding (call sends it as the browser client does)
var testBindings sync.Map

func newSession(t *testing.T, s *Service, cred string, admin bool) Session {
	t.Helper()
	ss, err := s.Sessions.New([]byte(cred), admin)
	if err != nil {
		t.Fatal(err)
	}
	testBindings.Store(ss.ID, ss.Binding)
	return ss
}

func errCode(w *httptest.ResponseRecorder) string {
	var v struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return v.Error
}

// Admin operations require "a session authenticated with an admin credential within the last 5 minutes".
// The last admin cannot be deleted
func TestAdminOperations(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	now := time.Unix(1_000_000, 0)
	s.Sessions.now = func() time.Time { return now }
	for _, r := range []Record{rec("admin1", true), rec("phone", false)} {
		if err := s.Store.Add(r); err != nil {
			t.Fatal(err)
		}
	}
	adm := newSession(t, s, "admin1", true)
	usr := newSession(t, s, "phone", false)
	admID, phoneID := EncodeID([]byte("admin1")), EncodeID([]byte("phone"))

	if w := call(t, s, "GET", "/api/credentials", "", "", ""); w.Code != 401 {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	if w := call(t, s, "GET", "/api/credentials", "", usr.ID, ""); w.Code != 403 || errCode(w) != "not_admin" {
		t.Fatalf("regular credential: %d %s", w.Code, errCode(w))
	}
	w := call(t, s, "GET", "/api/credentials", "", adm.ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"current":true`) {
		t.Fatalf("admin (just authenticated): %d %s", w.Code, w.Body.String())
	}
	// Delete and rename also require an Origin
	if w := call(t, s, "POST", "/api/credentials/rename", "", adm.ID, `{"id":"`+phoneID+`","label":"x"}`); w.Code != 403 {
		t.Fatalf("no Origin: %d", w.Code)
	}
	if w := call(t, s, "POST", "/api/credentials/rename", o, adm.ID, `{"id":"`+phoneID+`","label":"iPhone 15"}`); w.Code != 200 {
		t.Fatalf("rename: %d %s", w.Code, w.Body.String())
	}
	if r, _ := s.Store.Get([]byte("phone")); r.Label != "iPhone 15" {
		t.Fatal("the label did not change")
	}
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm.ID, `{"id":"`+admID+`"}`); w.Code != 409 || errCode(w) != "last_admin" {
		t.Fatalf("deleting the last admin: %d %s", w.Code, errCode(w))
	}

	// Re-authentication is required after 5 minutes
	now = now.Add(AdminReauthLimit + time.Second)
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm.ID, `{"id":"`+phoneID+`"}`); w.Code != 403 || errCode(w) != "reauth_required" {
		t.Fatalf("delete before re-authentication: %d %s", w.Code, errCode(w))
	}
	// After re-authenticating (new session) deletion works, and sessions of the deleted credential are revoked
	adm2 := newSession(t, s, "admin1", true)
	var gone []string
	s.OnDelete = func(id []byte) {
		if _, ok := s.Store.Get(id); ok {
			t.Error("OnDelete came before the passkey was removed")
		}
		gone = append(gone, string(id))
	}
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm2.ID, `{"id":"`+phoneID+`"}`); w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if len(gone) != 1 || gone[0] != "phone" {
		t.Fatalf("OnDelete: %q", gone)
	}
	if _, ok := s.Sessions.Get(usr.ID); ok {
		t.Fatal("a session of the deleted credential remains")
	}
}

// A login that finishes while its passkey is being deleted gets no session and no cookie
func TestNoSessionForDeletedPasskey(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	r := httptest.NewRequest("POST", "/api/login/finish", nil)
	r.Header.Set("Origin", o)
	w := httptest.NewRecorder()
	if _, err := s.startSession(w, r, []byte("deleted"), false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if n := len(s.Sessions.m); n != 0 {
		t.Errorf("%d sessions remain", n)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Error("a cookie was set")
	}
}

// Beginning enrollment with an invalid token counts as a failure; after 5 failures further failing attempts get 429,
// but a valid token and login still work (failures by others cannot lock the owner out)
func TestRegisterBeginLockout(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	tok, _, _ := s.Tokens.Issue(true, "")
	for i := 0; i < MaxFailures; i++ {
		if w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"wrong"}`); w.Code != 403 {
			t.Fatalf("attempt %d: %d", i+1, w.Code)
		}
	}
	w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"wrong"}`)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("failing attempts while locked out: %d", w.Code)
	}
	if w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"`+tok+`"}`); w.Code != 200 {
		t.Fatalf("a valid token while locked out: %d %s", w.Code, w.Body.String())
	}
	if w := call(t, s, "POST", "/api/login/begin", o, "", `{}`); w.Code != 200 {
		t.Fatalf("login begin while locked out: %d", w.Code)
	}
	// Unknown or forged ceremonies are failures as well, answered with 429 while locked out
	if w := call(t, s, "POST", "/api/login/finish", o, "", `{"ceremony":"forged","credential":{}}`); w.Code != 429 {
		t.Fatalf("forged ceremony while locked out: %d", w.Code)
	}
}

// Failures while locked out are counted and recorded once, not one by one
func TestLockoutDoesNotFillAudit(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	path := filepath.Join(t.TempDir(), "audit.log")
	a, err := audit.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	s.audit = a
	for range MaxFailures + 200 {
		call(t, s, "POST", "/api/login/finish", o, "", `{"ceremony":"forged","credential":{}}`)
	}
	lines := func() []string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(b)), "\n")
	}
	if l := lines(); len(l) != MaxFailures+1 {
		t.Fatalf("%d lines, want %d", len(l), MaxFailures+1)
	}
	s.reportRefused(GlobalKey)
	s.reportRefused(GlobalKey)
	l := lines()
	if len(l) != MaxFailures+2 || !strings.Contains(l[len(l)-1], `"refused":200`) {
		t.Fatalf("after the lockout: %d lines, last %s", len(l), l[len(l)-1])
	}
}

// Ceremonies are not stored on the server: any number can be begun, and only values issued by this gateway, of the
// right kind and not expired, are accepted
func TestCeremoniesAreSealed(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	var last string
	for i := 0; i < 500; i++ {
		w := call(t, s, "POST", "/api/login/begin", o, "", `{}`)
		if w.Code != 200 {
			t.Fatalf("begin %d: %d", i+1, w.Code)
		}
		var v struct{ Ceremony string }
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		last = v.Ceremony
	}
	if c := s.openCeremony(last, "login"); c == nil || c.Data == nil {
		t.Fatal("a ceremony issued by begin cannot be opened")
	}
	if c := s.openCeremony(last, "register"); c != nil {
		t.Fatal("a login ceremony was accepted as an enrollment")
	}
	b := []byte(last)
	b[len(b)/2] ^= 1
	if c := s.openCeremony(string(b), "login"); c != nil {
		t.Fatal("a modified ceremony was accepted")
	}
	other := testService(t, []string{o})
	if c := other.openCeremony(last, "login"); c != nil {
		t.Fatal("a ceremony issued by another gateway instance was accepted")
	}
	now := time.Now()
	s.now = func() time.Time { return now.Add(ceremonyTTL + time.Second) }
	if c := s.openCeremony(last, "login"); c != nil {
		t.Fatal("an expired ceremony was accepted")
	}
	s.now = time.Now
	c := s.openCeremony(last, "login")
	if !s.markUsed(c) || s.markUsed(c) || s.openCeremony(last, "login") != nil {
		t.Fatal("a ceremony that completed should not be usable again")
	}
}

// API requests need the binding as well as the cookie, and a session bound to an Origin is refused from another
func TestSessionNeedsBinding(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o, "http://localhost:9443"})
	ss, err := s.Sessions.NewFor([]byte("c"), true, o)
	if err != nil {
		t.Fatal(err)
	}
	req := func(cookie, binding, origin string) bool {
		r := httptest.NewRequest("GET", "/api/session", nil)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: CookieName, Value: cookie})
		}
		if binding != "" {
			r.Header.Set(BindingHeader, binding)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		_, ok := s.SessionFromRequest(r)
		return ok
	}
	if !req(ss.ID, ss.Binding, "") || !req(ss.ID, ss.Binding, o) {
		t.Fatal("cookie and binding should be accepted")
	}
	if req(ss.ID, "", "") || req(ss.ID, "wrong", "") || req("", ss.Binding, "") {
		t.Fatal("the cookie or the binding alone should not be accepted")
	}
	if req(ss.ID, ss.Binding, "http://localhost:9443") {
		t.Fatal("a session should not be accepted from another Origin")
	}
	// The cookie alone still chooses the page on a navigation, but neither that nor a request without the binding
	// extends the session's idle deadline
	now := time.Now()
	s.Sessions.now = func() time.Time { return now }
	before, _ := s.Sessions.Peek(ss.ID)
	now = now.Add(time.Minute)
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: ss.ID})
	if _, ok := s.SessionFromCookie(r); !ok {
		t.Fatal("SessionFromCookie should accept the cookie")
	}
	req(ss.ID, "wrong", "")
	if after, _ := s.Sessions.Peek(ss.ID); !after.LastSeen.Equal(before.LastSeen) {
		t.Fatal("the cookie alone extended the session")
	}
	req(ss.ID, ss.Binding, "")
	if after, _ := s.Sessions.Peek(ss.ID); !after.LastSeen.After(before.LastSeen) {
		t.Fatal("a request with the binding should extend the session")
	}
	// The WebSocket carries the binding as a subprotocol
	r = httptest.NewRequest("GET", "/ws", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: ss.ID})
	r.Header.Set("Sec-WebSocket-Protocol", WSProtocol+", "+WSBindingPrefix+ss.Binding)
	if _, ok := s.SessionFromRequest(r); !ok {
		t.Fatal("the binding subprotocol should be accepted")
	}
	// /api/session does not report a session without the binding
	if w := call(t, s, "GET", "/api/session", "", ss.ID, ""); strings.Contains(w.Body.String(), `"authenticated":true`) {
		t.Fatalf("cookie without binding: %s", w.Body.String())
	}
}

// Over TLS (or from an https Origin) the cookie uses the __Host- prefix, and logging out clears both names
func TestHostPrefixCookie(t *testing.T) {
	const ts = "https://host1.tailnet-example.ts.net"
	s := testService(t, []string{ts})
	r := httptest.NewRequest("POST", "/api/login/finish", nil)
	r.Header.Set("Origin", ts)
	w := httptest.NewRecorder()
	if err := s.Store.Add(rec("c", false)); err != nil {
		t.Fatal(err)
	}
	ss, err := s.startSession(w, r, []byte("c"), false)
	if err != nil {
		t.Fatal(err)
	}
	sc := w.Result().Cookies()[0]
	if sc.Name != SecureCookieName || !sc.Secure || sc.Path != "/" || sc.Domain != "" {
		t.Fatalf("cookie: %+v", sc)
	}
	r = httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: SecureCookieName, Value: ss.ID})
	if _, ok := s.SessionFromCookie(r); !ok {
		t.Fatal("the __Host- cookie is not read")
	}
	r = httptest.NewRequest("POST", "/api/logout", nil)
	r.Header.Set("Origin", ts)
	w = httptest.NewRecorder()
	s.setCookie(w, r, "", -1)
	names := map[string]bool{}
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			names[c.Name] = true
		}
	}
	if !names[SecureCookieName] || !names[CookieName] {
		t.Fatalf("logout should clear both cookie names: %v", names)
	}
}

func TestRegisterBeginReturnsOptions(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	_ = s.Store.Add(rec("existing", true))
	tok, _, _ := s.Tokens.Issue(false, "security-key")
	w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"`+tok+`"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	var v struct {
		Ceremony string
		Label    string
		Options  struct {
			PublicKey struct {
				RP                     struct{ ID string }
				AuthenticatorSelection map[string]any
				Attestation            string
				ExcludeCredentials     []map[string]any
			}
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	pk := v.Options.PublicKey
	if v.Ceremony == "" || v.Label != "security-key" || pk.RP.ID != "localhost" {
		t.Fatalf("response: %s", w.Body.String())
	}
	if pk.AuthenticatorSelection["residentKey"] != "required" || pk.AuthenticatorSelection["userVerification"] != "required" {
		t.Fatalf("residentKey/userVerification: %v", pk.AuthenticatorSelection)
	}
	if pk.Attestation != "" && pk.Attestation != "none" {
		t.Fatalf("attestation: %s", pk.Attestation)
	}
	if len(pk.ExcludeCredentials) != 1 {
		t.Fatalf("registered credentials are not excluded: %v", pk.ExcludeCredentials)
	}
	// begin does not consume the token (so cancelling Face ID can be retried), but the finish ceremony is one-time
	if _, ok := s.Tokens.Lookup(tok); !ok {
		t.Fatal("begin consumed the token")
	}
	c := s.openCeremony(v.Ceremony, "register")
	if c == nil || c.Token != tok {
		t.Fatal("the ceremony cannot be opened")
	}
	if !s.markUsed(c) || s.openCeremony(v.Ceremony, "register") != nil {
		t.Fatal("a ceremony should be usable only once")
	}
}

// With a direct TLS listener failures are counted per source IP; in the serve setup they share one counter
func TestPerSourceLimit(t *testing.T) {
	const o = "https://host1.rd.example.net:8443"
	newSvc := func(perSource bool) *Service {
		store, err := OpenStore(t.TempDir(), "rd.example.net")
		if err != nil {
			t.Fatal(err)
		}
		s, err := NewService(Config{RPID: "rd.example.net", RPName: "t", Origins: []string{o}, PerSourceLimit: perSource}, store, nil, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	callFrom := func(s *Service, remote, body string) int {
		mux := http.NewServeMux()
		s.Register(mux)
		r := httptest.NewRequest("POST", "/api/register/begin", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", o)
		r.Header.Set("Tailscale-User-Login", "someone@example.com") // not trusted
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	for _, perSource := range []bool{true, false} {
		s := newSvc(perSource)
		for i := 0; i < MaxFailures; i++ {
			if c := callFrom(s, "100.64.0.1:5000", `{"token":"wrong"}`); c != 403 {
				t.Fatalf("perSource=%v attempt %d: %d", perSource, i+1, c)
			}
		}
		if c := callFrom(s, "100.64.0.1:5001", `{"token":"wrong"}`); c != 429 {
			t.Fatalf("perSource=%v: the failing source should be locked out: %d", perSource, c)
		}
		other := callFrom(s, "100.64.0.2:5000", `{"token":"wrong"}`)
		if perSource && other != 403 {
			t.Fatalf("with per-source counting another IP should not be locked out: %d", other)
		}
		if !perSource && other != 429 {
			t.Fatalf("with a shared counter another IP should also be locked out: %d", other)
		}
		// Loopback (relayed by serve) uses the shared counter even with per-source counting
		if perSource {
			for i := 0; i < MaxFailures; i++ {
				callFrom(s, "127.0.0.1:6000", `{"token":"wrong"}`)
			}
			if c := callFrom(s, "[::1]:6000", `{"token":"wrong"}`); c != 429 {
				t.Fatalf("loopback should use the shared counter: %d", c)
			}
		}
	}
}
