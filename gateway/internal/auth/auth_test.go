package auth

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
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

// ---- 資格情報ストア ----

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
		t.Fatalf("RP ID ごとにファイルが分かれていません: %s %s", a.Path(), b.Path())
	}
	if bytes.Equal(a.UserID(), b.UserID()) {
		t.Fatal("user handle も RP ID ごとに別のはず")
	}
	if err := a.Add(rec("security-key", true)); err != nil {
		t.Fatal(err)
	}
	if len(b.Records()) != 0 {
		t.Fatal("別の RP ID のストアに資格情報が混ざっています")
	}
	if p := perm(t, dir); p != 0o700 {
		t.Fatalf("ディレクトリ %o、0700 のはず", p)
	}
	if p := perm(t, a.Path()); p != 0o600 {
		t.Fatalf("ファイル %o、0600 のはず", p)
	}

	// 開き直しても内容と user handle が保たれる
	a2, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a2.UserID(), a.UserID()) || len(a2.Records()) != 1 || !a2.Records()[0].Admin {
		t.Fatalf("再読み込みで内容が変わりました: %+v", a2.Records())
	}
}

func TestStoreFixesLoosePermissionsAndRejectsSymlink(t *testing.T) {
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
		t.Fatal("緩いパーミッションが直っていません")
	}
	// シンボリックリンクは拒否する
	target := filepath.Join(t.TempDir(), "elsewhere.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "example.com.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir, "example.com"); err == nil {
		t.Fatal("シンボリックリンクの資格情報ファイルは拒否するはず")
	}
}

// 書き換えは一時ファイル + rename（一時ファイルが残らず、inode が変わる）
func TestStoreAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(s.Path())
	if err := s.Add(rec("a", true)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(s.Path())
	if os.SameFile(before, after) {
		t.Fatal("rename による置き換えになっていません")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("一時ファイルが残っています: %v", ents)
	}
	var v storeFile
	b, _ := os.ReadFile(s.Path())
	if err := json.Unmarshal(b, &v); err != nil || len(v.Credentials) != 1 {
		t.Fatalf("内容が不正: %v", err)
	}
	// 書けないとき（ディレクトリを読み取り専用にする）は失敗し、メモリ上の内容も元のまま。
	// root はディレクトリの権限を無視して書けるので、この確かめは root では飛ばす（CI のコンテナなど）
	if os.Geteuid() == 0 {
		t.Log("root なので、書けないディレクトリの確かめを飛ばします")
		return
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := s.Add(rec("b", false)); err == nil {
		t.Fatal("書けないディレクトリで成功しました")
	}
	if len(s.Records()) != 1 {
		t.Fatal("失敗した追加がメモリに残っています")
	}
	b2, _ := os.ReadFile(s.Path())
	if !bytes.Equal(b, b2) {
		t.Fatal("失敗した書き込みで元のファイルが変わりました")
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
		t.Fatalf("重複は拒否するはず: %v", err)
	}
	if _, err := s.Delete([]byte("admin1")); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("最後の管理者は削除できないはず: %v", err)
	}
	if err := s.Add(rec("admin2", true)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete([]byte("admin1")); err != nil {
		t.Fatalf("管理者が 2 人いれば削除できるはず: %v", err)
	}
	if _, err := s.Delete([]byte("admin2")); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("残った最後の管理者は削除できないはず: %v", err)
	}
	if _, err := s.Delete([]byte("user1")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Delete([]byte("nobody")); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// 署名カウンタの後退は警告だけで拒否しない。保存済みのカウンタは下げない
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
		t.Fatalf("保存内容: %+v", got.Credential.Authenticator)
	}
	c.Authenticator.SignCount, c.Authenticator.CloneWarning = 11, false
	if regressed, _ := s.UpdateAfterLogin(&c); regressed {
		t.Fatal("増加は後退ではない")
	}
	if got, _ := s.Get([]byte("k")); got.Credential.Authenticator.SignCount != 11 {
		t.Fatal("カウンタが更新されていません")
	}
}

// ---- 登録トークン ----

func TestTokensOneTimeAndExpiry(t *testing.T) {
	tk := NewTokens()
	now := time.Unix(1_000_000, 0)
	tk.now = func() time.Time { return now }
	tok, e, err := tk.Issue(true, "iPhone")
	if err != nil {
		t.Fatal(err)
	}
	if len(tok) != 43 || e.Expires.Sub(now) != EnrollTokenTTL {
		t.Fatalf("トークン %q 期限 %v", tok, e.Expires)
	}
	if got, ok := tk.Lookup(tok); !ok || !got.Admin || got.Label != "iPhone" {
		t.Fatal("発行直後は有効のはず")
	}
	if _, ok := tk.Lookup(tok); !ok {
		t.Fatal("Lookup は消費しない")
	}
	if _, ok := tk.Consume(tok); !ok {
		t.Fatal("1 回目の消費は成功するはず")
	}
	if _, ok := tk.Consume(tok); ok {
		t.Fatal("再利用は拒否するはず")
	}
	if _, ok := tk.Lookup(tok); ok {
		t.Fatal("消費後は無効のはず")
	}

	tok2, _, _ := tk.Issue(false, "")
	now = now.Add(EnrollTokenTTL - time.Second)
	if _, ok := tk.Lookup(tok2); !ok {
		t.Fatal("期限内は有効のはず")
	}
	now = now.Add(time.Second)
	if _, ok := tk.Consume(tok2); ok {
		t.Fatal("期限切れは拒否するはず")
	}
	if len(tk.list) != 0 {
		t.Fatal("期限切れのトークンが破棄されていません")
	}
}

// 照合は定数時間比較（SHA-256 どうしを subtle.ConstantTimeCompare）で、似たトークンや長さ違いを通さない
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
			t.Errorf("%q を受理しました", bad)
		}
	}
	// トークンそのものは保持していない
	for _, e := range tk.list {
		if bytes.Contains(e.hash[:], []byte(tok)) {
			t.Fatal("トークンを平文で保持しています")
		}
	}
}

// ---- セッション ----

func TestSessionsExpiry(t *testing.T) {
	ss := NewSessions()
	now := time.Unix(1_000_000, 0)
	ss.now = func() time.Time { return now }
	var revoked []string
	ss.OnRevoke = func(id string) { revoked = append(revoked, id) }

	s, _ := ss.New([]byte("c"), true)
	if len(s.ID) != 43 {
		t.Fatalf("セッション ID は 32 バイト乱数の base64url のはず: %q", s.ID)
	}
	// アイドル 30 分未満で使い続ければ有効（25 分 × 28 回 ≒ 11.7 時間）
	for range 28 {
		now = now.Add(25 * time.Minute)
		if _, ok := ss.Get(s.ID); !ok {
			t.Fatalf("利用中に失効しました (%v)", now)
		}
	}
	// 12 時間の絶対期限
	now = time.Unix(1_000_000, 0).Add(SessionTTL)
	if _, ok := ss.Get(s.ID); ok {
		t.Fatal("12 時間で失効するはず")
	}
	// アイドル 30 分で失効
	now = time.Unix(2_000_000, 0)
	s2, _ := ss.New([]byte("c"), false)
	now = now.Add(SessionIdle)
	if _, ok := ss.Get(s2.ID); ok {
		t.Fatal("30 分無操作で失効するはず")
	}
	if len(revoked) != 2 {
		t.Fatalf("失効の通知: %v", revoked)
	}
}

func TestSessionsRevoke(t *testing.T) {
	ss := NewSessions()
	a, _ := ss.New([]byte("c1"), false)
	b, _ := ss.New([]byte("c1"), false)
	c, _ := ss.New([]byte("c2"), false)
	if !ss.Revoke(a.ID) || ss.Revoke(a.ID) {
		t.Fatal("ログアウトで即失効し、2 回目は何もしない")
	}
	if _, ok := ss.Get(a.ID); ok {
		t.Fatal("失効後に有効")
	}
	if n := ss.RevokeCredential([]byte("c1")); n != 1 {
		t.Fatalf("資格情報削除で失効した数 %d", n)
	}
	if _, ok := ss.Get(b.ID); ok {
		t.Fatal("削除した資格情報のセッションが有効")
	}
	if _, ok := ss.Get(c.ID); !ok {
		t.Fatal("他の資格情報のセッションは残るはず")
	}
}

func TestAdminFresh(t *testing.T) {
	ss := NewSessions()
	now := time.Unix(1_000_000, 0)
	ss.now = func() time.Time { return now }
	adm, _ := ss.New([]byte("a"), true)
	usr, _ := ss.New([]byte("u"), false)
	if !ss.AdminFresh(adm) || ss.AdminFresh(usr) {
		t.Fatal("管理者で認証直後のみ管理操作可")
	}
	now = now.Add(AdminReauthLimit + time.Second)
	adm, _ = ss.Get(adm.ID) // 利用しても認証時刻は更新されない
	if ss.AdminFresh(adm) {
		t.Fatal("5 分を過ぎたら再認証が必要")
	}
}

// ---- 失敗回数制限 ----

func TestLimiter(t *testing.T) {
	l := NewLimiter()
	now := time.Unix(1_000_000, 0)
	l.now = func() time.Time { return now }
	for i := 1; i < MaxFailures; i++ {
		if l.Fail("1.2.3.4") {
			t.Fatalf("%d 回目でロックしました", i)
		}
	}
	if !l.Fail("1.2.3.4") {
		t.Fatal("5 回目でロックするはず")
	}
	if ok, wait := l.Allowed("1.2.3.4"); ok || wait != LockoutPeriod {
		t.Fatalf("ロック中のはず: %v %v", ok, wait)
	}
	if ok, _ := l.Allowed("5.6.7.8"); !ok {
		t.Fatal("別の送信元は影響を受けない")
	}
	now = now.Add(LockoutPeriod)
	if ok, _ := l.Allowed("1.2.3.4"); !ok {
		t.Fatal("5 分後には解除")
	}
	// 成功で数え直し
	for range MaxFailures - 1 {
		l.Fail("x")
	}
	l.Success("x")
	if l.Fail("x") {
		t.Fatal("成功後は数え直すはず")
	}
}

// serve 構成ではループバックから届くので、ヘッダーを信頼せず全体共通のカウンタにする
func TestSourceKey(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:5555":        GlobalKey,
		"[::1]:5555":            GlobalKey,
		"100.100.10.20:4444":    "100.100.10.20",
		"[fd7a:115c:a1e0::1]:1": "fd7a:115c:a1e0::1",
		"garbage":               GlobalKey,
	} {
		if got := SourceKey(addr); got != want {
			t.Errorf("%s: %s want %s", addr, got, want)
		}
	}
	// Tailscale-User-Login などのヘッダーがあっても送信元の決め方は変わらない
	req := httptest.NewRequest("POST", "/api/login/finish", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("Tailscale-User-Login", "alice@example.com")
	req.Header.Set("X-Forwarded-For", "100.1.2.3")
	if SourceKey(req.RemoteAddr) != GlobalKey {
		t.Fatal("ヘッダーを信頼してはいけない")
	}
}

// ---- RP ID と Origin ----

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
		{RPID: "localhost", ListenPort: 8443, Loopback: false, TLS: true},                   // localhost はループバックのみ
		{RPID: ts, ListenPort: 8443, Loopback: true},                                        // 許可 Host なし
		{RPID: ts, ListenPort: 8443, Loopback: true, AllowHosts: []string{"a.example.com"}}, // 一致しない
		{RPID: "ts.net.example", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},
		{RPID: "net", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},       // 1 ラベル
		{RPID: "evil" + ts, ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}}, // 接尾辞だがドメイン境界でない
		{RPID: "HOST1.tailnet-example.ts.net", ListenPort: 8443, Loopback: true, AllowHosts: []string{ts}},
	}
	for _, p := range bad {
		if got, err := AllowedOrigins(p); err == nil {
			t.Errorf("%+v は拒否するはず: %v", p, got)
		}
	}
}

// ---- HTTP（Secure 属性・管理操作） ----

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
		{"TLS 待ち受け", true, "", true},
		{"serve 構成（https の許可 Origin）", false, ts, true},
		{"http の localhost", false, "http://localhost:8443", false},
		{"https だが許可されていない Origin", false, "https://evil.example", false},
		{"Origin なし", false, "", false},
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
	// 実際の Set-Cookie にも反映される
	r := httptest.NewRequest("POST", "/api/login/finish", nil)
	r.Header.Set("Origin", ts)
	w := httptest.NewRecorder()
	if _, err := s.startSession(w, r, []byte("c"), false); err != nil {
		t.Fatal(err)
	}
	sc := w.Result().Cookies()[0]
	if !sc.Secure || !sc.HttpOnly || sc.SameSite != http.SameSiteStrictMode || sc.Path != "/" || sc.MaxAge != int(SessionTTL.Seconds()) {
		t.Fatalf("Cookie の属性: %+v", sc)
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
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func errCode(w *httptest.ResponseRecorder) string {
	var v struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	return v.Error
}

// 管理操作は「直前 5 分以内に管理者資格情報で認証したセッション」だけ。最後の管理者は削除できない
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
	adm, _ := s.Sessions.New([]byte("admin1"), true)
	usr, _ := s.Sessions.New([]byte("phone"), false)
	admID, phoneID := EncodeID([]byte("admin1")), EncodeID([]byte("phone"))

	if w := call(t, s, "GET", "/api/credentials", "", "", ""); w.Code != 401 {
		t.Fatalf("未認証: %d", w.Code)
	}
	if w := call(t, s, "GET", "/api/credentials", "", usr.ID, ""); w.Code != 403 || errCode(w) != "not_admin" {
		t.Fatalf("一般資格情報: %d %s", w.Code, errCode(w))
	}
	w := call(t, s, "GET", "/api/credentials", "", adm.ID, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"current":true`) {
		t.Fatalf("管理者（認証直後）: %d %s", w.Code, w.Body.String())
	}
	// 削除・ラベル変更も Origin が必要
	if w := call(t, s, "POST", "/api/credentials/rename", "", adm.ID, `{"id":"`+phoneID+`","label":"x"}`); w.Code != 403 {
		t.Fatalf("Origin なし: %d", w.Code)
	}
	if w := call(t, s, "POST", "/api/credentials/rename", o, adm.ID, `{"id":"`+phoneID+`","label":"iPhone 15"}`); w.Code != 200 {
		t.Fatalf("ラベル変更: %d %s", w.Code, w.Body.String())
	}
	if r, _ := s.Store.Get([]byte("phone")); r.Label != "iPhone 15" {
		t.Fatal("ラベルが変わっていません")
	}
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm.ID, `{"id":"`+admID+`"}`); w.Code != 409 || errCode(w) != "last_admin" {
		t.Fatalf("最後の管理者の削除: %d %s", w.Code, errCode(w))
	}

	// 5 分を過ぎたら再認証が必要
	now = now.Add(AdminReauthLimit + time.Second)
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm.ID, `{"id":"`+phoneID+`"}`); w.Code != 403 || errCode(w) != "reauth_required" {
		t.Fatalf("再認証前の削除: %d %s", w.Code, errCode(w))
	}
	// 再認証（新しいセッション）後は削除でき、削除した資格情報のセッションは失効する
	adm2, _ := s.Sessions.New([]byte("admin1"), true)
	if w := call(t, s, "POST", "/api/credentials/delete", o, adm2.ID, `{"id":"`+phoneID+`"}`); w.Code != 200 {
		t.Fatalf("削除: %d %s", w.Code, w.Body.String())
	}
	if _, ok := s.Sessions.Get(usr.ID); ok {
		t.Fatal("削除した資格情報のセッションが残っています")
	}
}

// 不正なトークンでの登録開始は失敗として数え、5 回でロックする（全体共通カウンタ）
func TestRegisterBeginLockout(t *testing.T) {
	const o = "http://localhost:8443"
	s := testService(t, []string{o})
	tok, _, _ := s.Tokens.Issue(true, "")
	for i := 0; i < MaxFailures; i++ {
		if w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"wrong"}`); w.Code != 403 {
			t.Fatalf("%d 回目: %d", i+1, w.Code)
		}
	}
	// ロック中は正しいトークンでも受け付けない
	if w := call(t, s, "POST", "/api/register/begin", o, "", `{"token":"`+tok+`"}`); w.Code != 429 {
		t.Fatalf("ロック中: %d", w.Code)
	}
	if w := call(t, s, "POST", "/api/login/begin", o, "", `{}`); w.Code != 429 {
		t.Fatalf("ロック中はログインも受け付けない: %d", w.Code)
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
		t.Fatalf("応答: %s", w.Body.String())
	}
	if pk.AuthenticatorSelection["residentKey"] != "required" || pk.AuthenticatorSelection["userVerification"] != "required" {
		t.Fatalf("residentKey/userVerification: %v", pk.AuthenticatorSelection)
	}
	if pk.Attestation != "" && pk.Attestation != "none" {
		t.Fatalf("attestation: %s", pk.Attestation)
	}
	if len(pk.ExcludeCredentials) != 1 {
		t.Fatalf("登録済みの資格情報を除外していません: %v", pk.ExcludeCredentials)
	}
	// begin ではトークンを消費しない（Face ID を取り消してもやり直せる）が、finish の儀式は 1 回限り
	if _, ok := s.Tokens.Lookup(tok); !ok {
		t.Fatal("begin でトークンを消費しています")
	}
	if c := s.takeCeremony(v.Ceremony, "register"); c == nil {
		t.Fatal("儀式が保存されていません")
	}
	if c := s.takeCeremony(v.Ceremony, "register"); c != nil {
		t.Fatal("儀式は 1 回限りのはず")
	}
}

// 直接 TLS 待ち受けでは送信元 IP ごと、serve 構成では全体共通で失敗を数える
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
		r.Header.Set("Tailscale-User-Login", "someone@example.com") // 信頼しない
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	for _, perSource := range []bool{true, false} {
		s := newSvc(perSource)
		for i := 0; i < MaxFailures; i++ {
			if c := callFrom(s, "100.64.0.1:5000", `{"token":"wrong"}`); c != 403 {
				t.Fatalf("perSource=%v %d 回目: %d", perSource, i+1, c)
			}
		}
		if c := callFrom(s, "100.64.0.1:5001", `{"token":"wrong"}`); c != 429 {
			t.Fatalf("perSource=%v: 失敗した送信元はロックされるはず: %d", perSource, c)
		}
		other := callFrom(s, "100.64.0.2:5000", `{"token":"wrong"}`)
		if perSource && other != 403 {
			t.Fatalf("送信元ごとなら別の IP はロックされないはず: %d", other)
		}
		if !perSource && other != 429 {
			t.Fatalf("全体共通なら別の IP もロックされるはず: %d", other)
		}
		// ループバック（serve の中継）は、送信元ごとの設定でも全体共通のカウンタ
		if perSource {
			for i := 0; i < MaxFailures; i++ {
				callFrom(s, "127.0.0.1:6000", `{"token":"wrong"}`)
			}
			if c := callFrom(s, "[::1]:6000", `{"token":"wrong"}`); c != 429 {
				t.Fatalf("ループバックは共通のカウンタのはず: %d", c)
			}
		}
	}
}
