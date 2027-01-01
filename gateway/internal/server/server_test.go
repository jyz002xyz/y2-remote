package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
)

const ts = "host1.tailnet-example.ts.net"

func TestValidateListen(t *testing.T) {
	ok := []string{"127.0.0.1:8443", "[::1]:8443", "100.100.10.20:8443", "100.64.0.1:443", "[fd7a:115c:a1e0::1234:5678]:8443"}
	for _, a := range ok {
		if _, _, err := ValidateListen(a); err != nil {
			t.Errorf("%s should be allowed: %v", a, err)
		}
	}
	bad := []string{
		"0.0.0.0:8443", "[::]:8443", ":8443", "localhost:8443", "192.168.1.10:8443", "10.0.0.1:8443",
		"100.128.0.1:8443", // outside 100.64.0.0/10
		"127.0.0.2:8443",   // loopback is only 127.0.0.1 and ::1
		"[fd7a:115c:a1e1::1]:8443",
		"127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1", "host1.tailnet-example.ts.net:443",
	}
	for _, a := range bad {
		if _, _, err := ValidateListen(a); err == nil {
			t.Errorf("%s should be rejected", a)
		}
	}
}

func TestValidateICEIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "100.100.10.20", "fd7a:115c:a1e0::1234:5678"} {
		if _, err := ValidateICEIP(s); err != nil {
			t.Errorf("%s should be allowed: %v", s, err)
		}
	}
	for _, s := range []string{"0.0.0.0", "192.168.1.10", "100.128.0.1", "fe80::1", "example.com", ""} {
		if _, err := ValidateICEIP(s); err == nil {
			t.Errorf("%s should be rejected", s)
		}
	}
}

func base() Config {
	return Config{Listen: "127.0.0.1:8443", ICEPort: 8444, RPID: "localhost"}
}

// Startup rules for listen, TLS, ICE and RP ID
func TestMakePlanRules(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		ok   bool
	}{
		{"default (local)", func(*Config) {}, true},
		{"::1", func(c *Config) { c.Listen = "[::1]:8443" }, true},
		{"0.0.0.0 rejected", func(c *Config) { c.Listen = "0.0.0.0:8443" }, false},
		{"Tailscale without TLS rejected", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
		}, false},
		{"Tailscale with TLS", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
			c.TLSCert, c.TLSKey = "c.pem", "k.pem"
		}, true},
		{"certificate only rejected", func(c *Config) { c.TLSCert = "c.pem" }, false},
		{"key only rejected", func(c *Config) { c.TLSKey = "k.pem" }, false},
		{"ICE IP out of range", func(c *Config) { c.ICEIP = "192.168.1.10" }, false},
		{"ICE port collides", func(c *Config) { c.ICEPort = 8443 }, false},
		{"ICE port invalid", func(c *Config) { c.ICEPort = 0 }, false},
		{"serve setup", func(c *Config) { c.RPID, c.AllowHosts, c.ICEIP = ts, []string{ts}, "100.100.10.20" }, true},
		{"RP ID is the parent domain", func(c *Config) { c.RPID, c.AllowHosts = "tailnet-example.ts.net", []string{ts} }, true},
		{"RP ID and allowed Host mismatch", func(c *Config) { c.RPID, c.AllowHosts = ts, []string{"other.tailnet-example.ts.net"} }, false},
		{"RP ID is a subdomain", func(c *Config) { c.RPID, c.AllowHosts = "x."+ts, []string{ts} }, false},
		{"no allowed Host matching the RP ID", func(c *Config) { c.RPID = ts }, false},
		{"localhost RP ID while listening on Tailscale", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.TLSCert, c.TLSKey = "c.pem", "k.pem"
		}, false},
		{"port in allowed Host", func(c *Config) { c.AllowHosts = []string{ts + ":443"} }, false},
		{"IP as allowed Host", func(c *Config) { c.AllowHosts = []string{"100.100.10.20"} }, false},
		{"RP ID format", func(c *Config) { c.RPID = "../etc" }, false},
	}
	for _, c := range cases {
		cfg := base()
		c.mod(&cfg)
		_, err := MakePlan(cfg)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v", c.name, err)
		}
	}
}

// ICE uses -ice-ip, or the -listen IP if not given
func TestPlanICEIP(t *testing.T) {
	p, err := MakePlan(base())
	if err != nil {
		t.Fatal(err)
	}
	if p.ICEIP.String() != "127.0.0.1" {
		t.Fatalf("should be the -listen IP when not given: %s", p.ICEIP)
	}
	cfg := base()
	cfg.ICEIP = "100.100.10.20"
	if p, _ = MakePlan(cfg); p.ICEIP.String() != "100.100.10.20" {
		t.Fatalf("should be -ice-ip: %s", p.ICEIP)
	}
}

func TestPlanOrigins(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		want []string
	}{
		{"local", func(*Config) {}, []string{"http://localhost:8443"}},
		{"serve setup", func(c *Config) { c.RPID, c.AllowHosts = ts, []string{ts} }, []string{"https://" + ts}},
		{"direct TLS listening", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + ts + ":8443"}},
		{"with localhost, allowed Hosts do not become Origins", func(c *Config) { c.AllowHosts = []string{ts} }, []string{"http://localhost:8443"}},
	}
	for _, c := range cases {
		cfg := base()
		c.mod(&cfg)
		p, err := MakePlan(cfg)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(p.Origins, c.want) {
			t.Errorf("%s: %v want %v", c.name, p.Origins, c.want)
		}
	}
}

// newTestServer creates a server for testing only the HTTP part, without WebRTC, the helper or the admin socket.
func newTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	dir := t.TempDir()
	web := filepath.Join(dir, "web")
	if err := os.MkdirAll(filepath.Join(web, "i18n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"index.html", "login.html", "admin.html", "app.js", "admin.js", "keyinput.js", "touch.js", "cursor.js", "sdp.js", "sound.js", "fit.js", "login.js", "webauthn.js", "style.css", "i18n.js", "i18n/ja.js", "session.js"} {
		if err := os.WriteFile(filepath.Join(web, f), []byte("FILE:"+f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg.WebDir = web
	plan, err := MakePlan(cfg)
	if err != nil {
		t.Fatal(err)
	}
	store, err := auth.OpenStore(filepath.Join(dir, "cred"), cfg.RPID)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	svc, err := auth.NewService(auth.Config{RPID: cfg.RPID, RPName: "test", Origins: plan.Origins}, store, nil, log)
	if err != nil {
		t.Fatal(err)
	}
	return &Server{cfg: cfg, plan: plan, log: log, auth: svc}
}

// testBindings maps a session cookie value issued by login/loginAs to the session's binding
var testBindings sync.Map

func login(t *testing.T, s *Server) *http.Cookie { return loginAs(t, s, "cred", false) }

func loginAs(t *testing.T, s *Server, cred string, admin bool) *http.Cookie {
	t.Helper()
	ss, err := s.auth.Sessions.New([]byte(cred), admin)
	if err != nil {
		t.Fatal(err)
	}
	testBindings.Store(ss.ID, ss.Binding)
	return &http.Cookie{Name: auth.CookieName, Value: ss.ID}
}

// binding returns the binding of a cookie issued by login ("" for other cookies)
func binding(c *http.Cookie) string {
	if c == nil {
		return ""
	}
	if b, ok := testBindings.Load(c.Value); ok {
		return b.(string)
	}
	return ""
}

// addSession adds the cookie and, for an API request, its binding header (as the browser client does)
func addSession(req *http.Request, c *http.Cookie) {
	if c == nil {
		return
	}
	req.AddCookie(c)
	if b := binding(c); b != "" {
		req.Header.Set(auth.BindingHeader, b)
	}
}

// wsProtocols returns the subprotocols the browser client offers for the WebSocket
func wsProtocols(c *http.Cookie) []string {
	if b := binding(c); b != "" {
		return []string{auth.WSProtocol, auth.WSBindingPrefix + b}
	}
	return []string{auth.WSProtocol}
}

func get(h http.Handler, host, path string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Host = host
	if c != nil {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHostHeaderCheck(t *testing.T) {
	cfg := base()
	cfg.AllowHosts = []string{ts}
	h := newTestServer(t, cfg).Handler()
	for host, want := range map[string]int{
		"127.0.0.1:8443":    http.StatusOK,
		"localhost:8443":    http.StatusOK,
		ts:                  http.StatusOK,
		ts + ":443":         http.StatusOK, // when tailscale serve passes the port
		ts + ":8443":        http.StatusForbidden,
		ts + ":80":          http.StatusForbidden,
		"other.ts.net":      http.StatusForbidden,
		"evil.example:8443": http.StatusForbidden,
		"127.0.0.1:9999":    http.StatusForbidden,
		"localhost":         http.StatusForbidden,
	} {
		rec := get(h, host, "/", nil)
		if rec.Code != want {
			t.Errorf("Host %s: got %d want %d", host, rec.Code, want)
		}
		if want == http.StatusOK && rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("CSP header missing")
		}
	}
}

// A service worker that something else left in the browser for this address gets one that removes it, whatever its path is
func TestServiceWorkersAreRemoved(t *testing.T) {
	h := newTestServer(t, base()).Handler()
	for _, path := range []string{"/", "/sw.js", "/app.js", "/any/where.js", "/api/session"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "localhost:8443"
		req.Header.Set("Service-Worker", "script")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || rec.Body.String() != removeServiceWorker ||
			!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %v", path, rec.Code, rec.Header())
		}
		// Without these the browser keeps one with a wider scope than its path, or finds an old script in its cache
		if rec.Header().Get("Service-Worker-Allowed") != "/" || rec.Header().Get("Clear-Site-Data") != `"cache"` {
			t.Errorf("%s: %v", path, rec.Header())
		}
	}
	if rec := get(h, "localhost:8443", "/", nil); rec.Code != http.StatusOK || rec.Header().Get("Clear-Site-Data") != `"cache"` {
		t.Errorf("the page: %d %v", rec.Code, rec.Header())
	}
	if rec := get(h, "localhost:8443", "/sw.js", nil); rec.Code == http.StatusOK {
		t.Error("served to a page")
	}
}

// A browser that asks whether what it has cached is still good gets the whole file
func TestNeverNotModified(t *testing.T) {
	h := newTestServer(t, base()).Handler()
	for _, path := range []string{"/", "/enroll", "/login.js", "/style.css"} {
		for k, v := range map[string]string{
			"If-Modified-Since": "Fri, 01 Jan 2100 00:00:00 GMT", "If-None-Match": "*", "Range": "bytes=0-3",
			"If-Unmodified-Since": "Thu, 01 Jan 1970 00:00:00 GMT", "If-Match": `"x"`,
		} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = "localhost:8443"
			req.Header.Set(k, v)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), "FILE:") || rec.Body.Len() < 10 {
				t.Errorf("%s with %s: %d %q", path, k, rec.Code, rec.Body)
			}
		}
	}
}

// Without authentication, only the login page (and the files needed to show it) is served
func TestPagesRequireSession(t *testing.T) {
	s := newTestServer(t, base())
	h := s.Handler()
	host := "localhost:8443"
	check := func(path string, c *http.Cookie, code int, body string) {
		t.Helper()
		rec := get(h, host, path, c)
		if rec.Code != code || (body != "" && rec.Body.String() != body) {
			t.Errorf("%s (cookie=%v): %d %q, want %d %q", path, c != nil, rec.Code, rec.Body.String(), code, body)
		}
	}
	check("/", nil, 200, "FILE:login.html")
	check("/enroll", nil, 200, "FILE:login.html")
	check("/login.js", nil, 200, "FILE:login.js")
	check("/webauthn.js", nil, 200, "FILE:webauthn.js")
	// the translation files are needed by the login page, so they are public
	check("/i18n.js", nil, 200, "FILE:i18n.js")
	check("/i18n/ja.js", nil, 200, "FILE:i18n/ja.js")
	check("/session.js", nil, 200, "FILE:session.js")
	// ServeMux cleans the path and redirects to /app.js, which still requires a session (checked below)
	check("/i18n/../app.js", nil, 307, "")
	check("/style.css", nil, 200, "FILE:style.css")
	check("/app.js", nil, 401, "")
	check("/admin.js", nil, 401, "")
	check("/cursor.js", nil, 401, "")
	check("/sound.js", nil, 401, "")
	check("/fit.js", nil, 401, "")
	check("/shortcuts.js", nil, 401, "")
	check("/autokbd.js", nil, 401, "")
	check("/touchbar.js", nil, 401, "")
	check("/admin", nil, http.StatusSeeOther, "")
	check("/index.html", nil, 404, "")
	check("/login.html", nil, 404, "")
	check("/secret", nil, 404, "")
	check("/web/app.js", nil, 404, "")

	bogus := &http.Cookie{Name: auth.CookieName, Value: "bogus"}
	check("/", bogus, 200, "FILE:login.html")
	check("/app.js", bogus, 401, "")

	c := login(t, s)
	check("/", c, 200, "FILE:index.html")
	check("/app.js", c, 200, "FILE:app.js")
	check("/cursor.js", c, 200, "FILE:cursor.js")
	check("/admin", c, 200, "FILE:admin.html")
	check("/admin.js", c, 200, "FILE:admin.js")

	// After logout (revocation), the login page again
	s.auth.Sessions.Revoke(c.Value)
	check("/", c, 200, "FILE:login.html")
}

// The practice page is the page itself with one script more, for those who are logged in; and the page has that script tag
// exactly once
func TestPracticePage(t *testing.T) {
	s := newTestServer(t, base())
	page, err := os.ReadFile("../../../web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	index := filepath.Join(s.cfg.WebDir, "index.html")
	script := filepath.Join(s.cfg.WebDir, "practice.js")
	for f, b := range map[string][]byte{index: page, script: nil} {
		if err := os.WriteFile(f, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	h, c := s.Handler(), login(t, s)
	const host = "localhost:8443"
	if rec := get(h, host, "/practice", nil); rec.Code != http.StatusOK || rec.Body.String() != "FILE:login.html" {
		t.Errorf("without a login: %d %.40q", rec.Code, rec.Body)
	}
	if rec := get(h, host, "/practice.js", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("the script without a login: %d", rec.Code)
	}
	rec := get(h, host, "/practice", c)
	got := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Count(got, practiceScript) != 1 || strings.Index(got, practiceScript) > strings.Index(got, appScript) ||
		strings.Replace(got, practiceScript+"\n", "", 1) != string(page) {
		t.Errorf("the page: %d", rec.Code)
	}
	if get(h, host, "/", c).Body.String() != string(page) {
		t.Error("the usual page is another one")
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" || rec.Header().Get("Clear-Site-Data") == "" {
		t.Errorf("headers: %v", rec.Header())
	}
	// Without the script or the place for it, it would connect to the host
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if rec := get(h, host, "/practice", c); rec.Code != http.StatusNotFound {
		t.Errorf("without practice.js: %d", rec.Code)
	}
	if err := os.WriteFile(script, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(index, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := get(h, host, "/practice", c); rec.Code != http.StatusNotFound {
		t.Errorf("a page without app.js: %d", rec.Code)
	}
}

// /ws requires a valid session and an exact match with an allowed Origin
func TestWebSocketRequiresSessionAndOrigin(t *testing.T) {
	s := newTestServer(t, base())
	h := s.Handler()
	c := login(t, s)
	const host, origin = "localhost:8443", "http://localhost:8443"
	cases := []struct {
		name   string
		host   string
		origin string
		cookie *http.Cookie
		want   int
	}{
		{"ok", host, origin, c, http.StatusSwitchingProtocols},
		{"no session", host, origin, nil, http.StatusUnauthorized},
		{"invalid session", host, origin, &http.Cookie{Name: auth.CookieName, Value: "x"}, http.StatusUnauthorized},
		{"different origin", host, "https://evil.example", c, http.StatusForbidden},
		{"127.0.0.1 origin", "127.0.0.1:8443", "http://127.0.0.1:8443", c, http.StatusForbidden},
		{"no Origin", host, "", c, http.StatusForbidden},
		{"https", host, "https://localhost:8443", c, http.StatusForbidden},
	}
	for _, tc := range cases {
		if got := wsStatus(t, h, tc.host, tc.origin, tc.cookie); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

// serve setup: whether Host has no port or :443, only an exact match with https://<name> is accepted as Origin
func TestWebSocketServeConfig(t *testing.T) {
	cfg := base()
	cfg.RPID, cfg.AllowHosts, cfg.ICEIP = ts, []string{ts}, "100.100.10.20"
	s := newTestServer(t, cfg)
	h := s.Handler()
	c := login(t, s)
	for _, host := range []string{ts, ts + ":443"} {
		for origin, want := range map[string]int{
			"https://" + ts:          http.StatusSwitchingProtocols,
			"http://" + ts:           http.StatusForbidden,
			"https://" + ts + ":443": http.StatusForbidden,
			"https://" + ts + ".":    http.StatusForbidden,
			"HTTPS://" + ts:          http.StatusForbidden,
			"http://localhost:8443":  http.StatusForbidden, // with a ts.net RP ID, localhost is not an Origin
			"https://evil.example":   http.StatusForbidden,
		} {
			if got := wsStatus(t, h, host, origin, c); got != want {
				t.Errorf("Host %q Origin %q: got %d want %d", host, origin, got, want)
			}
		}
	}
	if got := wsStatus(t, h, ts+":8443", "https://"+ts, c); got != http.StatusForbidden {
		t.Errorf("Host %s:8443 should be rejected: %d", ts, got)
	}
}

func wsStatus(t *testing.T, h http.Handler, host, origin string, c *http.Cookie) int {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/ws", nil)
	req.Host = host
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if c != nil {
		req.AddCookie(c)
	}
	req.Header.Set("Sec-WebSocket-Protocol", strings.Join(wsProtocols(c), ", "))
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==") // sample nonce from RFC 6455 (not a secret) gitleaks:allow
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// State-changing API calls are accepted only from allowed Origins
func TestAPIRequiresOrigin(t *testing.T) {
	s := newTestServer(t, base())
	h := s.Handler()
	for origin, want := range map[string]int{
		"":                      http.StatusForbidden,
		"https://evil.example":  http.StatusForbidden,
		"http://127.0.0.1:8443": http.StatusForbidden,
		"http://localhost:8443": http.StatusOK,
	} {
		req := httptest.NewRequest("POST", "/api/login/begin", strings.NewReader("{}"))
		req.Host = "localhost:8443"
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("Origin %q: got %d want %d (%s)", origin, rec.Code, want, rec.Body.String())
		}
	}
}

// Phase 1b direct TLS setup: the RP ID is rd.example.net shared by all hosts, and the Origin includes the listen port
func TestPlanDirectTLS(t *testing.T) {
	const rp, host = "rd.example.net", "host1.rd.example.net"
	cases := []struct {
		name      string
		mod       func(*Config)
		origins   []string
		hosts     []string
		perSource bool
	}{
		{"direct TLS (8443)", func(c *Config) {
			c.Listen, c.ICEIP = "100.100.10.20:8443", "100.100.10.20"
			c.RPID, c.AllowHosts = rp, []string{host}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + host + ":8443"}, []string{host + ":8443", "100.100.10.20:8443"}, true},
		{"direct TLS (443)", func(c *Config) {
			c.Listen, c.ICEPort = "100.100.10.20:443", 8444
			c.RPID, c.AllowHosts = rp, []string{host}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + host}, []string{host, host + ":443"}, true},
		{"serve setup (serve terminates 443, no port)", func(c *Config) {
			c.RPID, c.AllowHosts, c.ICEIP = rp, []string{host}, "100.100.10.20"
		}, []string{"https://" + host}, []string{host, host + ":443"}, false},
		{"TLS on loopback (self-test)", func(c *Config) {
			c.Listen = "127.0.0.1:18453"
			c.ICEPort = 18454
			c.RPID, c.AllowHosts = rp, []string{host}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + host + ":18453"}, []string{host + ":18453"}, false},
	}
	for _, c := range cases {
		cfg := base()
		c.mod(&cfg)
		p, err := MakePlan(cfg)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if !reflect.DeepEqual(p.Origins, c.origins) {
			t.Errorf("%s: Origin %v want %v", c.name, p.Origins, c.origins)
		}
		for _, h := range c.hosts {
			if !p.Hosts[h] {
				t.Errorf("%s: Host %s should be accepted (%v)", c.name, h, p.Hosts)
			}
		}
		if p.PerSourceLimit() != c.perSource {
			t.Errorf("%s: per-source failure limit %v want %v", c.name, p.PerSourceLimit(), c.perSource)
		}
	}
	// An RP ID that is not a parent of the host name is rejected by the existing check
	cfg := base()
	cfg.Listen, cfg.RPID, cfg.AllowHosts = "100.100.10.20:8443", "example.net.example", []string{host}
	cfg.TLSCert, cfg.TLSKey = "c", "k"
	if _, err := MakePlan(cfg); err == nil {
		t.Fatal("should be rejected unless the RP ID is a parent domain of the allowed Host")
	}
}

// If the certificate cannot be read at startup, startup is refused with an error that shows the cause
func TestNewRejectsMissingCert(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Listen: "100.100.10.20:8443", ICEPort: 8444, RPID: "rd.example.net",
		AllowHosts: []string{"host1.rd.example.net"},
		TLSCert:    filepath.Join(dir, "fullchain.pem"), TLSKey: filepath.Join(dir, "privkey.pem"),
		CredDir: filepath.Join(dir, "cred"), AuditPath: filepath.Join(dir, "audit.log"),
		Socket: filepath.Join(dir, "h.sock"), AdminSocket: filepath.Join(dir, "a.sock"), WebDir: dir}
	_, err := New(cfg, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "check that the certificate has been issued") {
		t.Fatalf("a missing certificate should be rejected with a reason: %v", err)
	}
	if _, err := os.Stat(cfg.AuditPath); err == nil {
		t.Fatal("the audit log was created even though startup was refused")
	}
}

func TestHostLayout(t *testing.T) {
	for _, c := range []struct {
		layout string
		ok     bool
	}{{"", true}, {"us", true}, {"jp", true}, {"fr", false}, {"JP", false}} {
		dir := t.TempDir()
		// There is no certificate, so even a valid layout is rejected later. Only check whether it is a layout error
		cfg := Config{Listen: "100.100.10.20:8443", ICEPort: 8444, RPID: "rd.example.net",
			AllowHosts: []string{"host1.rd.example.net"}, HostLayout: c.layout,
			TLSCert: filepath.Join(dir, "fullchain.pem"), TLSKey: filepath.Join(dir, "privkey.pem"),
			CredDir: filepath.Join(dir, "cred"), AuditPath: filepath.Join(dir, "audit.log"),
			Socket: filepath.Join(dir, "h.sock"), AdminSocket: filepath.Join(dir, "a.sock"), WebDir: dir}
		_, err := New(cfg, slog.New(slog.DiscardHandler))
		if layoutErr := err != nil && strings.Contains(err.Error(), "keyboard layout"); layoutErr == c.ok {
			t.Errorf("%q: %v", c.layout, err)
		}
	}
}
