package server

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
)

const ts = "host1.tailnet-example.ts.net"

func TestValidateListen(t *testing.T) {
	ok := []string{"127.0.0.1:8443", "[::1]:8443", "100.100.10.20:8443", "100.64.0.1:443", "[fd7a:115c:a1e0::1234:5678]:8443"}
	for _, a := range ok {
		if _, _, err := ValidateListen(a); err != nil {
			t.Errorf("%s は許可されるはず: %v", a, err)
		}
	}
	bad := []string{
		"0.0.0.0:8443", "[::]:8443", ":8443", "localhost:8443", "192.168.1.10:8443", "10.0.0.1:8443",
		"100.128.0.1:8443", // 100.64.0.0/10 の外
		"127.0.0.2:8443",   // ループバックは 127.0.0.1 と ::1 だけ
		"[fd7a:115c:a1e1::1]:8443",
		"127.0.0.1:0", "127.0.0.1:70000", "127.0.0.1", "host1.tailnet-example.ts.net:443",
	}
	for _, a := range bad {
		if _, _, err := ValidateListen(a); err == nil {
			t.Errorf("%s は拒否されるはず", a)
		}
	}
}

func TestValidateICEIP(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "::1", "100.100.10.20", "fd7a:115c:a1e0::1234:5678"} {
		if _, err := ValidateICEIP(s); err != nil {
			t.Errorf("%s は許可されるはず: %v", s, err)
		}
	}
	for _, s := range []string{"0.0.0.0", "192.168.1.10", "100.128.0.1", "fe80::1", "example.com", ""} {
		if _, err := ValidateICEIP(s); err == nil {
			t.Errorf("%s は拒否されるはず", s)
		}
	}
}

func base() Config {
	return Config{Listen: "127.0.0.1:8443", ICEPort: 8444, RPID: "localhost"}
}

// 待ち受け・TLS・ICE・RP ID の起動規則
func TestMakePlanRules(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		ok   bool
	}{
		{"既定（ローカル）", func(*Config) {}, true},
		{"::1", func(c *Config) { c.Listen = "[::1]:8443" }, true},
		{"0.0.0.0 は拒否", func(c *Config) { c.Listen = "0.0.0.0:8443" }, false},
		{"Tailscale で TLS なしは拒否", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
		}, false},
		{"Tailscale で TLS あり", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
			c.TLSCert, c.TLSKey = "c.pem", "k.pem"
		}, true},
		{"証明書だけは拒否", func(c *Config) { c.TLSCert = "c.pem" }, false},
		{"鍵だけは拒否", func(c *Config) { c.TLSKey = "k.pem" }, false},
		{"ICE IP が範囲外", func(c *Config) { c.ICEIP = "192.168.1.10" }, false},
		{"ICE ポート重複", func(c *Config) { c.ICEPort = 8443 }, false},
		{"ICE ポート不正", func(c *Config) { c.ICEPort = 0 }, false},
		{"serve 構成", func(c *Config) { c.RPID, c.AllowHosts, c.ICEIP = ts, []string{ts}, "100.100.10.20" }, true},
		{"RP ID が親ドメイン", func(c *Config) { c.RPID, c.AllowHosts = "tailnet-example.ts.net", []string{ts} }, true},
		{"RP ID と許可 Host が不一致", func(c *Config) { c.RPID, c.AllowHosts = ts, []string{"other.tailnet-example.ts.net"} }, false},
		{"RP ID が子ドメイン", func(c *Config) { c.RPID, c.AllowHosts = "x."+ts, []string{ts} }, false},
		{"RP ID に対応する許可 Host なし", func(c *Config) { c.RPID = ts }, false},
		{"localhost で Tailscale 待ち受け", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.TLSCert, c.TLSKey = "c.pem", "k.pem"
		}, false},
		{"許可 Host にポート", func(c *Config) { c.AllowHosts = []string{ts + ":443"} }, false},
		{"許可 Host に IP", func(c *Config) { c.AllowHosts = []string{"100.100.10.20"} }, false},
		{"RP ID の書式", func(c *Config) { c.RPID = "../etc" }, false},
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

// ICE は -ice-ip、未指定なら -listen の IP
func TestPlanICEIP(t *testing.T) {
	p, err := MakePlan(base())
	if err != nil {
		t.Fatal(err)
	}
	if p.ICEIP.String() != "127.0.0.1" {
		t.Fatalf("未指定なら -listen の IP のはず: %s", p.ICEIP)
	}
	cfg := base()
	cfg.ICEIP = "100.100.10.20"
	if p, _ = MakePlan(cfg); p.ICEIP.String() != "100.100.10.20" {
		t.Fatalf("-ice-ip のはず: %s", p.ICEIP)
	}
}

func TestPlanOrigins(t *testing.T) {
	cases := []struct {
		name string
		mod  func(*Config)
		want []string
	}{
		{"ローカル", func(*Config) {}, []string{"http://localhost:8443"}},
		{"serve 構成", func(c *Config) { c.RPID, c.AllowHosts = ts, []string{ts} }, []string{"https://" + ts}},
		{"TLS 直接待ち受け", func(c *Config) {
			c.Listen = "100.100.10.20:8443"
			c.RPID, c.AllowHosts = ts, []string{ts}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + ts + ":8443"}},
		{"localhost では許可 Host を Origin にしない", func(c *Config) { c.AllowHosts = []string{ts} }, []string{"http://localhost:8443"}},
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

// newTestServer は WebRTC・ヘルパー・管理用ソケットなしで HTTP 部分だけを試すサーバーを作る。
func newTestServer(t *testing.T, cfg Config) *Server {
	t.Helper()
	dir := t.TempDir()
	web := filepath.Join(dir, "web")
	if err := os.Mkdir(web, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"index.html", "login.html", "admin.html", "app.js", "admin.js", "keyinput.js", "touch.js", "cursor.js", "sdp.js", "login.js", "webauthn.js", "style.css"} {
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

func login(t *testing.T, s *Server) *http.Cookie {
	t.Helper()
	ss, err := s.auth.Sessions.New([]byte("cred"), false)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Cookie{Name: auth.CookieName, Value: ss.ID}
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
		ts + ":443":         http.StatusOK, // tailscale serve がポート付きで渡す場合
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
			t.Errorf("CSP ヘッダがありません")
		}
	}
}

// 未認証時はログイン画面（と、その表示に必要なファイル）だけを配信する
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
	check("/style.css", nil, 200, "FILE:style.css")
	check("/app.js", nil, 401, "")
	check("/admin.js", nil, 401, "")
	check("/cursor.js", nil, 401, "")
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

	// ログアウト（失効）後は再びログイン画面
	s.auth.Sessions.Revoke(c.Value)
	check("/", c, 200, "FILE:login.html")
}

// /ws は有効なセッションと許可 Origin の完全一致を要求する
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
		{"正常", host, origin, c, http.StatusSwitchingProtocols},
		{"セッションなし", host, origin, nil, http.StatusUnauthorized},
		{"不正なセッション", host, origin, &http.Cookie{Name: auth.CookieName, Value: "x"}, http.StatusUnauthorized},
		{"別オリジン", host, "https://evil.example", c, http.StatusForbidden},
		{"127.0.0.1 のオリジン", "127.0.0.1:8443", "http://127.0.0.1:8443", c, http.StatusForbidden},
		{"Origin なし", host, "", c, http.StatusForbidden},
		{"https", host, "https://localhost:8443", c, http.StatusForbidden},
	}
	for _, tc := range cases {
		if got := wsStatus(t, h, tc.host, tc.origin, tc.cookie); got != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, got, tc.want)
		}
	}
}

// serve 構成：Host がポートなしでも :443 付きでも、Origin は https://<名前> の完全一致だけ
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
			"http://localhost:8443":  http.StatusForbidden, // RP ID が ts.net 名なら localhost は Origin にならない
			"https://evil.example":   http.StatusForbidden,
		} {
			if got := wsStatus(t, h, host, origin, c); got != want {
				t.Errorf("Host %q Origin %q: got %d want %d", host, origin, got, want)
			}
		}
	}
	if got := wsStatus(t, h, ts+":8443", "https://"+ts, c); got != http.StatusForbidden {
		t.Errorf("Host %s:8443 は拒否するはず: %d", ts, got)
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
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==") // RFC 6455 の見本の nonce（秘密ではない） gitleaks:allow
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// API の状態変更は許可 Origin からだけ受け付ける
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

// フェーズ1b の直接 TLS 構成：RP ID は全ホスト共通の rd.example.net、Origin は待ち受けポート付き
func TestPlanDirectTLS(t *testing.T) {
	const rp, host = "rd.example.net", "host1.rd.example.net"
	cases := []struct {
		name      string
		mod       func(*Config)
		origins   []string
		hosts     []string
		perSource bool
	}{
		{"直接 TLS（8443）", func(c *Config) {
			c.Listen, c.ICEIP = "100.100.10.20:8443", "100.100.10.20"
			c.RPID, c.AllowHosts = rp, []string{host}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + host + ":8443"}, []string{host + ":8443", "100.100.10.20:8443"}, true},
		{"直接 TLS（443）", func(c *Config) {
			c.Listen, c.ICEPort = "100.100.10.20:443", 8444
			c.RPID, c.AllowHosts = rp, []string{host}
			c.TLSCert, c.TLSKey = "c", "k"
		}, []string{"https://" + host}, []string{host, host + ":443"}, true},
		{"serve 構成（443 は serve が終端、ポートなし）", func(c *Config) {
			c.RPID, c.AllowHosts, c.ICEIP = rp, []string{host}, "100.100.10.20"
		}, []string{"https://" + host}, []string{host, host + ":443"}, false},
		{"ループバックで TLS（セルフテスト）", func(c *Config) {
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
				t.Errorf("%s: Host %s を受け付けるはず（%v）", c.name, h, p.Hosts)
			}
		}
		if p.PerSourceLimit() != c.perSource {
			t.Errorf("%s: 送信元ごとの失敗制限 %v want %v", c.name, p.PerSourceLimit(), c.perSource)
		}
	}
	// ホスト名の親でない RP ID は既存の検査で拒否される
	cfg := base()
	cfg.Listen, cfg.RPID, cfg.AllowHosts = "100.100.10.20:8443", "example.net.example", []string{host}
	cfg.TLSCert, cfg.TLSKey = "c", "k"
	if _, err := MakePlan(cfg); err == nil {
		t.Fatal("RP ID が許可 Host の親ドメインでなければ拒否するはず")
	}
}

// 起動時に証明書を読めなければ、原因が分かるエラーで起動を拒否する
func TestNewRejectsMissingCert(t *testing.T) {
	dir := t.TempDir()
	cfg := Config{Listen: "100.100.10.20:8443", ICEPort: 8444, RPID: "rd.example.net",
		AllowHosts: []string{"host1.rd.example.net"},
		TLSCert:    filepath.Join(dir, "fullchain.pem"), TLSKey: filepath.Join(dir, "privkey.pem"),
		CredDir: filepath.Join(dir, "cred"), AuditPath: filepath.Join(dir, "audit.log"),
		Socket: filepath.Join(dir, "h.sock"), AdminSocket: filepath.Join(dir, "a.sock"), WebDir: dir}
	_, err := New(cfg, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "証明書の発行が済んでいるか") {
		t.Fatalf("証明書がないときは理由つきで拒否するはず: %v", err)
	}
	if _, err := os.Stat(cfg.AuditPath); err == nil {
		t.Fatal("拒否したのに監査ログが作られています")
	}
}

func TestHostLayout(t *testing.T) {
	for _, c := range []struct {
		layout string
		ok     bool
	}{{"", true}, {"us", true}, {"jp", true}, {"fr", false}, {"JP", false}} {
		dir := t.TempDir()
		// 証明書がないので、キー配列を通っても後で拒否される。キー配列の誤りかどうかだけを見る
		cfg := Config{Listen: "100.100.10.20:8443", ICEPort: 8444, RPID: "rd.example.net",
			AllowHosts: []string{"host1.rd.example.net"}, HostLayout: c.layout,
			TLSCert: filepath.Join(dir, "fullchain.pem"), TLSKey: filepath.Join(dir, "privkey.pem"),
			CredDir: filepath.Join(dir, "cred"), AuditPath: filepath.Join(dir, "audit.log"),
			Socket: filepath.Join(dir, "h.sock"), AdminSocket: filepath.Join(dir, "a.sock"), WebDir: dir}
		_, err := New(cfg, slog.New(slog.DiscardHandler))
		if layoutErr := err != nil && strings.Contains(err.Error(), "キー配列"); layoutErr == c.ok {
			t.Errorf("%q: %v", c.layout, err)
		}
	}
}
