package settings

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
)

var testDefaults = map[string]string{
	"listen": "127.0.0.1:8443", "ice-ip": "", "ice-port": "8444", "rp-id": "localhost", "rp-name": "y2-remote", "allow-host": "",
	"tls-cert": "/etc/y2-remote/tls/fullchain.pem", "tls-key": "/etc/y2-remote/tls/privkey.pem",
	"idle-timeout": "30m0s", "idle-warn": "1m0s", "host-layout": "us",
	"client-low-latency": "true", "client-cursor-local": "true", "client-hud-details": "false", "client-text-method": "ibus",
}

// fakeProber は、busy に入れたアドレスを使用中として扱う。
type fakeProber struct{ busy map[string]bool }

func (p fakeProber) TCP(a string) error {
	if p.busy["tcp "+a] {
		return errors.New("address already in use")
	}
	return nil
}
func (p fakeProber) UDP(a string) error {
	if p.busy["udp "+a] {
		return errors.New("address already in use")
	}
	return nil
}

type fakeInfo struct{ i server.Info }

func (f fakeInfo) Info() server.Info { return f.i }

type fakeApplier struct {
	mu   sync.Mutex
	last Live
	n    int
}

func (a *fakeApplier) ApplyLive(l Live) { a.mu.Lock(); a.last = l; a.n++; a.mu.Unlock() }

type auditRec struct {
	event  string
	fields map[string]any
}

type env struct {
	t        *testing.T
	dir      string
	file     string
	state    string
	m        *Manager
	audit    []auditRec
	restarts chan struct{}
	applier  *fakeApplier
	now      time.Time
	mu       sync.Mutex
}

func newEnv(t *testing.T, content string, mod func(*Options)) *env {
	t.Helper()
	e := &env{t: t, dir: t.TempDir(), restarts: make(chan struct{}, 8), applier: &fakeApplier{}, now: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}
	e.file = filepath.Join(e.dir, "gateway.conf")
	e.state = filepath.Join(e.dir, "state")
	if content != "" {
		if err := os.WriteFile(e.file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	layers, err := readTestLayer(e.file)
	if err != nil {
		t.Fatal(err)
	}
	opt := Options{
		Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Trial: time.Minute,
		Now: e.clock,
		Audit: func(ev string, f map[string]any) {
			e.mu.Lock()
			e.audit = append(e.audit, auditRec{ev, f})
			e.mu.Unlock()
		},
		Prober:  fakeProber{},
		Restart: func() { e.restarts <- struct{}{} },
	}
	if mod != nil {
		mod(&opt)
	}
	e.m = New(opt)
	e.m.Attach(e.applier, fakeInfo{server.Info{Listen: "127.0.0.1:8443", ICE: "127.0.0.1:8444"}})
	return e
}

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *env) events() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, a := range e.audit {
		out = append(out, a.event)
	}
	return out
}

func (e *env) read() string {
	b, err := os.ReadFile(e.file)
	if err != nil {
		return "<なし>"
	}
	return string(b)
}

func readTestLayer(path string) ([]Layer, error) {
	l := Layer{Source: SourceFile, Path: path, Values: map[string][]string{}}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		k = strings.TrimSpace(k)
		l.Values[k] = append(l.Values[k], strings.TrimSpace(v))
	}
	return []Layer{l}, nil
}

func ch(kv ...string) []admin.Change {
	var out []admin.Change
	for _, s := range kv {
		k, v, _ := strings.Cut(s, "=")
		out = append(out, admin.Change{Key: k, Value: v})
	}
	return out
}

func errorText(r admin.Result) string {
	var b []string
	for _, e := range r.Errors {
		b = append(b, e.Key+":"+e.Message)
	}
	return strings.Join(b, " | ")
}

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		changes []admin.Change
		wantErr string // 空なら成功
		restart bool
	}{
		{"即時の項目", ch("idle-timeout=10m"), "", false},
		{"再起動の項目", ch("ice-port=18444"), "", true},
		{"1024 未満の待ち受け", ch("listen=127.0.0.1:80"), "1024 未満", false},
		{"1024 未満の ICE", ch("ice-port=443"), "1024 未満", false},
		{"待ち受けと ICE が同じ", ch("ice-port=8443"), "ICE", false},
		{"範囲外のポート", ch("ice-port=70000"), "1〜65535", false},
		{"ループバックでも Tailscale でもない", ch("listen=192.0.2.1:8443"), "", false},
		{"知らない項目", ch("foo=1"), "知らない項目", false},
		{"変えられない項目", ch("cred-dir=/tmp/x"), "管理用ソケットからは変えられません", false},
		{"同じ項目が 2 回", ch("idle-warn=30s", "idle-warn=20s"), "2 回", false},
		{"値が同じ", ch("idle-timeout=30m"), "今と同じ", false},
		{"無操作の時間が短すぎる", ch("idle-timeout=2s"), "0（切らない）", false},
		{"キー配列", ch("host-layout=de"), "us・jp", false},
		{"真偽", ch("client-low-latency=maybe"), "true か false", false},
		{"相対パス", ch("tls-cert=cert.pem"), "絶対パス", false},
		{"許可する Host が大文字", ch("allow-host=Host.Example.net"), "", false},
		{"RP ID と許可する Host が合わない", ch("rp-id=example.org", "allow-host=a.example.net"), "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, "", nil)
			r := e.m.Validate(c.changes)
			if c.name == "ループバックでも Tailscale でもない" || c.name == "許可する Host が大文字" || c.name == "RP ID と許可する Host が合わない" {
				if r.OK {
					t.Fatalf("通ってしまいました: %+v", r)
				}
				return
			}
			if c.wantErr == "" {
				if !r.OK {
					t.Fatalf("断られました: %s", errorText(r))
				}
				if r.Restart != c.restart {
					t.Fatalf("restart = %v、期待 %v", r.Restart, c.restart)
				}
				return
			}
			if r.OK || !strings.Contains(errorText(r), c.wantErr) {
				t.Fatalf("誤り %q を期待しましたが %q（ok=%v）", c.wantErr, errorText(r), r.OK)
			}
		})
	}
}

func TestValidatePortInUse(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.Prober = fakeProber{busy: map[string]bool{"tcp 127.0.0.1:18443": true, "udp 127.0.0.1:18444": true}}
	})
	if r := e.m.Validate(ch("listen=127.0.0.1:18443")); r.OK || !strings.Contains(errorText(r), "ほかのプログラム") {
		t.Fatalf("使用中の待ち受けのポートが通りました: %+v", r)
	}
	if r := e.m.Validate(ch("ice-port=18444")); r.OK || !strings.Contains(errorText(r), "UDP") {
		t.Fatalf("使用中の ICE のポートが通りました: %+v", r)
	}
	// 今使っているアドレス（自分）は使用中とみなさない：待ち受けの IP の書き方を変えるだけ
	if r := e.m.Validate(ch("listen=127.0.0.1:8443", "idle-warn=30s")); !r.OK {
		t.Fatalf("自分のアドレスが使用中と判定されました: %s", errorText(r))
	}
}

func TestValidateRPIDWarning(t *testing.T) {
	e := newEnv(t, "", nil)
	r := e.m.Validate(ch("rp-id=localhost.localdomain"))
	// localhost 以外の RP ID は許可 Origin の Host と合わないので断られる。合う組み合わせで警告を確かめる
	if r.OK {
		t.Fatalf("合わない RP ID が通りました")
	}
	e2 := newEnv(t, "listen = 100.100.10.20:8443\ntls-cert = /nonexistent/c.pem\ntls-key = /nonexistent/k.pem\n", func(o *Options) {
		o.LoadCert = func(string, string) error { return nil }
	})
	r = e2.m.Validate(ch("rp-id=example.net", "allow-host=host1.example.net"))
	if !r.OK {
		t.Fatalf("断られました: %s", errorText(r))
	}
	if len(r.Warnings) == 0 || !strings.Contains(strings.Join(r.Warnings, ""), "パスキー") {
		t.Fatalf("パスキーの警告がありません: %v", r.Warnings)
	}
}

func TestValidateCertRequiredOffLoopback(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.LoadCert = func(c, k string) error { return errors.New("証明書を読めません") }
	})
	r := e.m.Validate(ch("listen=100.100.10.20:8443", "rp-id=example.net", "allow-host=host1.example.net"))
	if r.OK || !strings.Contains(errorText(r), "証明書を読めません") {
		t.Fatalf("読めない証明書で通りました: %+v", r)
	}
}

func TestLockedAndNotWritable(t *testing.T) {
	e := newEnv(t, "", func(o *Options) {
		o.Layers = append(o.Layers, Layer{Source: SourceCommandLine, Values: map[string][]string{"ice-port": {"9000"}}})
	})
	resp := e.m.Set(ch("ice-port=18444"), true, "test")
	if resp.Code != "locked" {
		t.Fatalf("コマンドラインの項目が書き換えられました: %+v", resp)
	}
	e2 := newEnv(t, "", func(o *Options) { o.WritePath = ""; o.Layers = nil })
	resp = e2.m.Set(ch("idle-timeout=10m"), true, "test")
	if resp.Code != "not_writable" {
		t.Fatalf("-config none で書き換えられました: %+v", resp)
	}
}

func TestSetLive(t *testing.T) {
	e := newEnv(t, "# コメント\nidle-timeout = 20m\nhost-layout = us\n", nil)
	resp := e.m.Set(ch("idle-timeout=10m", "host-layout=jp", "client-low-latency=false"), false, "y2-remotectl")
	if resp.Error != "" {
		t.Fatalf("断られました: %+v", resp)
	}
	if resp.After != nil {
		t.Fatalf("即時の変更で再起動が求められました")
	}
	got := e.read()
	want := "# コメント\nidle-timeout = 10m0s\nhost-layout = jp\nclient-low-latency = false\n"
	if got != want {
		t.Fatalf("設定ファイル:\n%s\n期待:\n%s", got, want)
	}
	if st, _ := os.Stat(e.file); st.Mode().Perm() != 0o600 {
		t.Fatalf("権限 %v", st.Mode().Perm())
	}
	l := e.applier.last
	if l.IdleTimeout != 10*time.Minute || l.HostLayout != "jp" || l.Client.LowLatency {
		t.Fatalf("反映されていません: %+v", l)
	}
	if ev := e.events(); len(ev) != 1 || ev[0] != "settings_change" {
		t.Fatalf("監査ログ %v", ev)
	}
	cs := e.audit[0].fields["changes"].([]admin.ValueChange)
	if len(cs) != 3 || cs[0].Key != "idle-timeout" || cs[0].Old != "20m0s" || cs[0].New != "10m0s" {
		t.Fatalf("監査ログの変更 %+v", cs)
	}
	if e.audit[0].fields["by"] != "y2-remotectl" {
		t.Fatalf("by %v", e.audit[0].fields["by"])
	}
	// 既定に戻す：行を消す
	if resp := e.m.Set([]admin.Change{{Key: "host-layout", Reset: true}}, false, "t"); resp.Error != "" {
		t.Fatal(resp.Error)
	}
	if strings.Contains(e.read(), "host-layout") {
		t.Fatalf("行が消えていません:\n%s", e.read())
	}
}

func TestSetRestartRequiresConfirm(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	resp := e.m.Set(ch("ice-port=18444"), false, "t")
	if resp.Code != "restart_required" {
		t.Fatalf("code %q", resp.Code)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("書いてしまいました")
	}
	if p, _ := LoadPending(e.state); p != nil {
		t.Fatalf("確定待ちが残りました")
	}
}

// restartFlow は、再起動の項目を変え、新しいプロセスを模して Manager を作り直す。
func restartFlow(t *testing.T, e *env) *Manager {
	t.Helper()
	resp := e.m.Set(ch("ice-port=18444"), true, "y2-remotectl")
	if resp.Error != "" || resp.After == nil {
		t.Fatalf("再起動が求められません: %+v", resp)
	}
	if !strings.Contains(e.read(), "ice-port = 18444") {
		t.Fatalf("書かれていません: %s", e.read())
	}
	p, err := LoadPending(e.state)
	if err != nil || p == nil || p.Phase != PhaseApplying || p.Backup != "ice-port = 8444\n" {
		t.Fatalf("確定待ち %+v %v", p, err)
	}
	if r := e.m.Set(ch("idle-timeout=10m"), false, "t"); r.Code != "busy" {
		t.Fatalf("確定待ちの間の変更が断られません: %+v", r)
	}
	// 再起動の後のプロセス
	layers, _ := readTestLayer(e.file)
	m2 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Trial: time.Minute, Now: e.clock,
		Audit: func(ev string, f map[string]any) {
			e.mu.Lock()
			e.audit = append(e.audit, auditRec{ev, f})
			e.mu.Unlock()
		},
		Prober:  fakeProber{},
		Restart: func() { e.restarts <- struct{}{} }})
	if a := m2.Begin(); a != StartNormal {
		t.Fatalf("Begin %v", a)
	}
	return m2
}

func TestTrialConfirm(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	tr := m2.Trial()
	if tr == nil || tr.Phase != PhaseTrial || tr.RemainingMS != 60000 {
		t.Fatalf("確定待ち %+v", tr)
	}
	if _, ok := m2.TrialDeadline(); !ok {
		t.Fatal("期限がありません")
	}
	if err := m2.Confirm("client"); err != nil {
		t.Fatal(err)
	}
	if p, _ := LoadPending(e.state); p != nil {
		t.Fatal("確定待ちが残りました")
	}
	if !strings.Contains(e.read(), "ice-port = 18444") {
		t.Fatal("確定した設定が消えました")
	}
	if l := LoadLast(e.state); l == nil || l.Result != "confirmed" || l.By != "client" {
		t.Fatalf("last %+v", l)
	}
	if err := m2.Confirm("client"); !errors.Is(err, ErrNoTrial) {
		t.Fatalf("2 回目の確定 %v", err)
	}
	ev := strings.Join(e.events(), ",")
	if ev != "settings_change,settings_trial,settings_confirm" {
		t.Fatalf("監査ログ %s", ev)
	}
}

func TestTrialRevert(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	resp := m2.Handle(admin.Request{Cmd: "config_revert", By: "y2-remote-settings"})
	if resp.Error != "" || resp.After == nil {
		t.Fatalf("取り消し %+v", resp)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("元に戻っていません: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Result != "reverted" || l.Reason != ReasonRequest {
		t.Fatalf("last %+v", l)
	}
	if r := m2.Handle(admin.Request{Cmd: "config_confirm"}); r.Code != "no_trial" {
		t.Fatalf("取り消した後の確定 %+v", r)
	}
}

func TestTrialTimeout(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.opt.Trial = 50 * time.Millisecond
	// 期限は Pending の TrialSeconds（1 分）で決まる。時計を進めてから期限の処理を呼ぶ
	m2.Listening()
	e.advance(59 * time.Second)
	m2.expire()
	if e.read() != "ice-port = 18444\n" {
		t.Fatal("期限の前に戻りました")
	}
	e.advance(2 * time.Second)
	m2.expire()
	select {
	case <-e.restarts:
	case <-time.After(2 * time.Second):
		t.Fatal("再起動が求められません")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("元に戻っていません: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Reason != ReasonTimeout {
		t.Fatalf("last %+v", l)
	}
}

func TestTrialTimerFires(t *testing.T) {
	// 本物のタイマーで期限が来ることを確かめる（短い期限）
	e := newEnv(t, "ice-port = 8444\n", func(o *Options) { o.Now = time.Now })
	resp := e.m.Set(ch("ice-port=18444"), true, "t")
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	p, _ := LoadPending(e.state)
	p.TrialSeconds = 0
	_ = savePending(e.state, p)
	layers, _ := readTestLayer(e.file)
	m2 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Now: time.Now, Prober: fakeProber{},
		Restart: func() { e.restarts <- struct{}{} }})
	m2.Begin()
	m2.Listening()
	select {
	case <-e.restarts:
	case <-time.After(3 * time.Second):
		t.Fatal("期限が来ません")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("元に戻っていません: %s", e.read())
	}
}

func TestStartFailedReverts(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	if !m2.StartFailed(errors.New("listen tcp: address already in use")) {
		t.Fatal("確定待ちなのに元に戻しません")
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("元に戻っていません: %s", e.read())
	}
	if l := LoadLast(e.state); l == nil || l.Reason != ReasonStartFailed || !strings.Contains(l.Error, "already in use") {
		t.Fatalf("last %+v", l)
	}
	last := e.audit[len(e.audit)-1]
	if last.event != "settings_revert" || last.fields["reason"] != ReasonStartFailed {
		t.Fatalf("監査ログ %+v", last)
	}
	// 確定待ちがなければ何もしない
	if m2.StartFailed(errors.New("x")) {
		t.Fatal("確定待ちがないのに true")
	}
}

func TestBeginExpiredAndForeign(t *testing.T) {
	e := newEnv(t, "ice-port = 8444\n", nil)
	m2 := restartFlow(t, e)
	m2.Listening()
	// プロセスが落ち、期限を過ぎてから起動した
	e.advance(2 * time.Minute)
	layers, _ := readTestLayer(e.file)
	m3 := New(Options{Defaults: testDefaults, Layers: layers, WritePath: e.file, StateDir: e.state, Now: e.clock, Prober: fakeProber{}})
	if a := m3.Begin(); a != StartRestart {
		t.Fatalf("Begin %v", a)
	}
	if e.read() != "ice-port = 8444\n" {
		t.Fatalf("元に戻っていません: %s", e.read())
	}

	// ほかの設定ファイルの確定待ちには触れない
	e2 := newEnv(t, "ice-port = 8444\n", nil)
	restartFlow(t, e2)
	other := New(Options{Defaults: testDefaults, WritePath: filepath.Join(e2.dir, "other.conf"), StateDir: e2.state, Now: e2.clock})
	if a := other.Begin(); a != StartNormal || other.StartFailed(errors.New("x")) {
		t.Fatal("ほかの設定ファイルの確定待ちに触れました")
	}
	if p, _ := LoadPending(e2.state); p == nil {
		t.Fatal("確定待ちが消えました")
	}
}

func TestRecover(t *testing.T) {
	e := newEnv(t, "", nil)
	if resp := e.m.Set(ch("ice-port=18444"), true, "t"); resp.Error != "" {
		t.Fatal(resp.Error)
	}
	p, err := Recover(e.state, time.Now())
	if err != nil || p == nil {
		t.Fatalf("recover %v %v", p, err)
	}
	if _, err := os.Stat(e.file); !os.IsNotExist(err) {
		t.Fatal("もとはなかった設定ファイルが残りました")
	}
	if p, _ := Recover(e.state, time.Now()); p != nil {
		t.Fatal("2 回目も戻しました")
	}
}

func TestItemsAndStatus(t *testing.T) {
	e := newEnv(t, "allow-host = a.example.net\nallow-host = b.example.net\n", func(o *Options) {
		o.Layers = append(o.Layers, Layer{Source: SourceCommandLine, Values: map[string][]string{"rp-name": {"x"}}})
	})
	got := map[string]admin.Item{}
	for _, it := range e.m.Items() {
		got[it.Key] = it
	}
	if len(got) != len(items) {
		t.Fatalf("項目の数 %d", len(got))
	}
	if a := got["allow-host"]; a.Value != "a.example.net,b.example.net" || a.Source != SourceFile {
		t.Fatalf("allow-host %+v", a)
	}
	if r := got["rp-name"]; !r.Locked || r.Value != "x" || r.Source != SourceCommandLine {
		t.Fatalf("rp-name %+v", r)
	}
	if l := got["listen"]; l.Source != SourceDefault || !l.Restart || l.Kind != KindServer {
		t.Fatalf("listen %+v", l)
	}
	if c := got["client-text-method"]; c.Kind != KindClient || len(c.Choices) != 2 || c.Restart {
		t.Fatalf("client-text-method %+v", c)
	}
	st := e.m.Status()
	if st.ConfigFile != e.file || !st.Writable || st.Trial != nil || st.TrialPeriod != 60 {
		t.Fatalf("status %+v", st)
	}
}

func TestAuditOmitsSecrets(t *testing.T) {
	// 秘密の項目は値を残さない（今は該当がないので、一時的に印を付けて確かめる）
	it := itemByKey["rp-name"]
	it.secret = true
	defer func() { it.secret = false }()
	e := newEnv(t, "", nil)
	resp := e.m.Set(ch("rp-name=SECRETVALUE"), true, "t")
	if resp.Error != "" {
		t.Fatal(resp.Error)
	}
	for _, a := range e.audit {
		for _, c := range a.fields["changes"].([]admin.ValueChange) {
			if strings.Contains(c.Old+c.New, "SECRETVALUE") {
				t.Fatalf("秘密の値が監査ログに残りました: %+v", c)
			}
		}
	}
	if strings.Contains(resp.Result.Changes[0].New, "SECRETVALUE") {
		t.Fatal("秘密の値が応答に入りました")
	}
}
