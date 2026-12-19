// Package server は静的ファイル配信、WebSocket シグナリング、セッション管理を担う。
// フェーズ1a から WebAuthn（パスキー）による認証を必須にした（docs/ARCHITECTURE.md）。
package server

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/auth"
	gwipc "github.com/jyz002xyz/y2-remote/gateway/internal/ipc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/rtc"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Config はゲートウェイの設定。
type Config struct {
	Listen      string // HTTP/WebSocket の待ち受け（ip:port。ループバックか Tailscale のアドレス帯）
	ICEPort     int    // ICE の UDP/TCP のポート
	ICEIP       string // ICE で使う IP（空なら Listen の IP）。ループバックか Tailscale のアドレス帯
	WebDir      string // 静的クライアントのディレクトリ
	Socket      string // ヘルパーの IPC ソケット
	AdminSocket string // 管理用ソケット（登録トークンの発行）

	// AllowHosts は待ち受けアドレス（と localhost）に加えて受け付ける Host 名（ポートなし）。
	// serve 構成では tailscale serve の MagicDNS 名を指定する。
	AllowHosts []string

	RPID   string // WebAuthn の RP ID（既定 localhost）
	RPName string // WebAuthn の RP 表示名

	// TLSCert, TLSKey はゲートウェイ自身が TLS で待ち受ける場合の証明書と鍵（ループバック以外では必須）。
	// ファイルの更新を検知して読み直す（gateway/internal/tlscert）
	TLSCert, TLSKey string

	CredDir   string // 資格情報の置き場所（空なら既定）
	AuditPath string // 監査ログ（空なら既定）

	// IdleTimeout は、クライアントからの入力（ポインタの移動を含む）がこの時間ないときに接続を切る時間（0 なら切らない）。
	// IdleWarn は、切る何秒前にクライアントへ予告するか（IdleTimeout より短いこと）。gateway の既定は 30 分と 1 分
	IdleTimeout, IdleWarn time.Duration
	// HostLayout はホストのキー配列（us・jp。空なら DefaultHostLayout）。クライアントの鍵入力の欄が、文字をキーに直すときに使う
	HostLayout string

	// Audit は監査ログ（nil なら AuditPath を開く。渡したものは閉じない）。設定の変更の記録と共有する
	Audit *audit.Log
	// OnListening は待ち受けを始めたときに呼ぶ（設定の変更の確定待ちを始める。docs/SETTINGS.md）
	OnListening func()
	// Settings は確定待ちの状態と、クライアントからの確定・取り消し（nil なら確定待ちはない）
	Settings SettingsHooks
	// AdminHandler は管理用ソケットの enroll 以外の要求（設定の読み書き）
	AdminHandler admin.HandlerFunc
}

var (
	tailnetV4 = mustCIDR("100.64.0.0/10")
	tailnetV6 = mustCIDR("fd7a:115c:a1e0::/48")
)

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func isTailnet(ip net.IP) bool { return tailnetV4.Contains(ip) || tailnetV6.Contains(ip) }

func parseIP(s string) net.IP {
	ip := net.ParseIP(s)
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

// ValidateListen は -listen を確認する。許すのはループバック（127.0.0.1, ::1）と
// Tailscale のアドレス帯（100.64.0.0/10, fd7a:115c:a1e0::/48）の IP リテラルだけ。
// 0.0.0.0・::・ホスト名・他の IP はすべて拒否する。
func ValidateListen(addr string) (net.IP, int, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, 0, fmt.Errorf("待ち受けアドレスを解釈できません %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, 0, fmt.Errorf("ポート番号が不正です %q", portStr)
	}
	ip := parseIP(host)
	if ip == nil {
		return nil, 0, fmt.Errorf("待ち受けには IP アドレスを指定してください（指定: %q）", host)
	}
	if ip.Equal(net.IPv4(127, 0, 0, 1)) || ip.Equal(net.IPv6loopback) || isTailnet(ip) {
		return ip, port, nil
	}
	return nil, 0, fmt.Errorf("待ち受けはループバック（127.0.0.1, ::1）か Tailscale のアドレス帯（100.64.0.0/10, fd7a:115c:a1e0::/48）に限ります（指定: %s）", host)
}

// ValidateICEIP は ICE で使う IP がループバックか Tailscale のアドレス帯であることを確認する。
func ValidateICEIP(s string) (net.IP, error) {
	ip := parseIP(s)
	if ip == nil {
		return nil, fmt.Errorf("IP アドレスとして解釈できません %q", s)
	}
	if ip.IsLoopback() || isTailnet(ip) {
		return ip, nil
	}
	return nil, fmt.Errorf("ICE の IP はループバックか Tailscale のアドレス帯（100.64.0.0/10, fd7a:115c:a1e0::/48）に限ります（指定: %s）", s)
}

// ValidateAllowHost は追加で許可する Host 名の書式を確認する（小文字の FQDN、ポート・IP・ワイルドカード不可）。
func ValidateAllowHost(h string) error {
	if err := auth.ValidateDNSName(h, 2); err != nil {
		return fmt.Errorf("許可 Host が不正です: %w", err)
	}
	return nil
}

// Plan は設定を検証した結果（待ち受け・ICE・許可 Host・許可 Origin）。
type Plan struct {
	ListenIP   net.IP
	ListenPort int
	Loopback   bool
	TLS        bool
	ICEIP      net.IP
	Origins    []string
	Hosts      map[string]bool // Host ヘッダとして受け付ける値
}

// PerSourceLimit は、ログイン・登録の失敗回数を送信元 IP ごとに数えるかを返す。
// ゲートウェイが Tailscale のアドレスで直接 TLS 待ち受けするときは、送信元の Tailscale IP が見えるので IP ごとにする。
// ループバック待ち受け（serve 構成とローカル）では送信元がすべて 127.0.0.1 に見えるので、全体共通のカウンタにする。
func (p *Plan) PerSourceLimit() bool { return p.TLS && !p.Loopback }

// MakePlan は設定を検証する（ファイルやソケットには触れない）。
// 起動の規則（docs/ARCHITECTURE.md）：
//   - -listen はループバックか Tailscale のアドレス帯のみ
//   - ループバック以外で待ち受けるなら -tls-cert / -tls-key が必須
//   - ICE は -ice-ip（なければ -listen の IP）のホスト候補だけ
//   - RP ID は許可 Origin のホストと一致するかその親ドメイン
func MakePlan(cfg Config) (*Plan, error) {
	ip, port, err := ValidateListen(cfg.Listen)
	if err != nil {
		return nil, err
	}
	p := &Plan{ListenIP: ip, ListenPort: port, Loopback: ip.IsLoopback()}
	if (cfg.TLSCert == "") != (cfg.TLSKey == "") {
		return nil, errors.New("-tls-cert と -tls-key は両方指定してください")
	}
	p.TLS = cfg.TLSCert != ""
	if !p.Loopback && !p.TLS {
		return nil, fmt.Errorf("ループバック以外（%s）で待ち受けるには -tls-cert と -tls-key が必要です", ip)
	}
	if cfg.ICEPort < 1 || cfg.ICEPort > 65535 {
		return nil, fmt.Errorf("ICE のポート番号が不正です (%d)", cfg.ICEPort)
	}
	if cfg.ICEPort == port {
		return nil, errors.New("ICE のポートは待ち受けポートと別にしてください")
	}
	p.ICEIP = ip
	if cfg.ICEIP != "" {
		if p.ICEIP, err = ValidateICEIP(cfg.ICEIP); err != nil {
			return nil, err
		}
	}
	for _, h := range cfg.AllowHosts {
		if err := ValidateAllowHost(h); err != nil {
			return nil, err
		}
	}
	rpID := cfg.RPID
	if rpID == "" {
		rpID = "localhost"
	}
	p.Origins, err = auth.AllowedOrigins(auth.OriginParams{
		RPID: rpID, ListenPort: port, Loopback: p.Loopback, TLS: p.TLS, AllowHosts: cfg.AllowHosts,
	})
	if err != nil {
		return nil, err
	}

	ps := strconv.Itoa(port)
	p.Hosts = map[string]bool{net.JoinHostPort(ip.String(), ps): true}
	if p.Loopback {
		p.Hosts["localhost:"+ps] = true
	}
	for _, h := range cfg.AllowHosts {
		// tailscale serve 等がポート付きで渡す場合に備え :443 付きも受け付ける。TLS 待ち受けならそのポートも
		p.Hosts[h] = true
		p.Hosts[h+":443"] = true
		if p.TLS {
			p.Hosts[h+":"+ps] = true
		}
	}
	return p, nil
}

// Server はゲートウェイ本体。
type Server struct {
	cfg   Config
	plan  *Plan
	log   *slog.Logger
	certs *tlscert.Reloader // TLS 待ち受けのときだけ
	auth  *auth.Service
	audit *audit.Log
	admin *admin.Server

	engine *rtc.Engine
	link   *gwipc.Link
	cursor *cursorRelay // ホストのカーソルの中継（cursor.go）

	mu         sync.Mutex
	cur        *session
	closing    bool           // 終了処理中は新しい画面共有の接続を受け付けない
	sessions   sync.WaitGroup // 実行中の handleWS（終了時に、ピアを閉じ終えるまで待つ）
	videoInfo  *ipc.Control
	textMethod *ipc.Control // ヘルパーが最後に知らせた確定文字列の入れ方（text_method）
	// textMethodNow は textMethod の Method の写し（入力の件数を数えるピアが、mu を取らずに読む。ピアの mu を持ったまま
	// 読まれるので、ロックの順序を作らないため）
	textMethodNow atomic.Value
	scrollPref    *ipc.Control // ヘルパーが最後に知らせたスクロールの向き（scroll_pref）
	clients       int          // 認証済みの画面共有の接続（handleWS）の数。0 になったらヘルパーに画面の取得の停止を求める

	// 実際のストリームの SPS から求めた H.264 の profile-level-id。画面の取得を始めるたびとヘルパーの切断で空に戻す。
	// plidCh は profile-level-id が分かった時点で閉じる（startPeer が待つ）
	plid   string
	plidCh chan struct{}
	// captureMu は link.SetCapture の呼び出しを直列にする（clients の最新の値を順序どおりに伝えるため）
	captureMu sync.Mutex
	// profileWait は offer の処理で SPS を待つ上限
	profileWait time.Duration
	// live は即時に反映する設定（ApplyLive）
	live atomic.Pointer[Live]
	// ownAudit は、監査ログを自分で開いた（閉じる）か
	ownAudit bool
}

// New は設定を検証して Server を作る。資格情報ストア・監査ログ・管理用ソケット・ICE ソケットを開く。
func New(cfg Config, log *slog.Logger) (_ *Server, err error) {
	if cfg.RPID == "" {
		cfg.RPID = "localhost"
	}
	if cfg.RPName == "" {
		cfg.RPName = "y2-remote"
	}
	plan, err := MakePlan(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.HostLayout == "" {
		cfg.HostLayout = DefaultHostLayout
	}
	if !validHostLayouts[cfg.HostLayout] {
		return nil, fmt.Errorf("ホストのキー配列は us か jp にしてください（指定: %q）", cfg.HostLayout)
	}
	if err := ValidateIdle(cfg.IdleTimeout, cfg.IdleWarn); err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, plan: plan, log: log}
	var closers []func()
	defer func() {
		if err != nil {
			for i := len(closers) - 1; i >= 0; i-- {
				closers[i]()
			}
		}
	}()

	if plan.TLS {
		// 読めなければ原因（グループ・ファイルなし・組の食い違い・期限切れ）が分かるエラーで起動を拒否する
		if s.certs, err = tlscert.New(cfg.TLSCert, cfg.TLSKey, log.With("component", "tls")); err != nil {
			return nil, err
		}
		cur := s.certs.Current()
		log.Info("TLS の証明書を読みました", append([]any{"cert", cfg.TLSCert}, tlscert.Describe(cur)...)...)
		if bad := tlscert.Uncovered(cur, cfg.AllowHosts); len(bad) > 0 {
			log.Warn("証明書が対象にしない許可 Host があります（ブラウザで証明書のエラーになります）", "hosts", bad)
		}
	}

	s.ApplyLive(Live{IdleTimeout: cfg.IdleTimeout, IdleWarn: cfg.IdleWarn, HostLayout: cfg.HostLayout, Client: DefaultClientDefaults})
	if cfg.Audit != nil {
		s.audit = cfg.Audit
	} else {
		if cfg.AuditPath == "" {
			if cfg.AuditPath, err = audit.DefaultPath(); err != nil {
				return nil, err
			}
		}
		if s.audit, err = audit.Open(cfg.AuditPath); err != nil {
			return nil, err
		}
		s.ownAudit = true
		closers = append(closers, func() { s.audit.Close() })
	}

	if cfg.CredDir == "" {
		if cfg.CredDir, err = auth.DefaultCredentialDir(); err != nil {
			return nil, err
		}
	}
	store, err := auth.OpenStore(cfg.CredDir, cfg.RPID)
	if err != nil {
		return nil, err
	}
	if s.auth, err = auth.NewService(auth.Config{RPID: cfg.RPID, RPName: cfg.RPName, Origins: plan.Origins, PerSourceLimit: plan.PerSourceLimit(), SessionExtra: s.sessionExtra},
		store, s.audit, log.With("component", "auth")); err != nil {
		return nil, err
	}
	s.auth.Sessions.OnRevoke = s.onSessionRevoked

	if s.engine, err = rtc.NewEngine(plan.ICEIP, cfg.ICEPort); err != nil {
		return nil, err
	}
	closers = append(closers, s.engine.Close)

	if s.admin, err = admin.Listen(cfg.AdminSocket, s.enroll, log.With("component", "admin")); err != nil {
		return nil, err
	}
	s.admin.SetHandler(cfg.AdminHandler)

	s.plidCh = make(chan struct{})
	s.profileWait = 3 * time.Second
	s.cursor = newCursorRelay(s.cursorTarget)
	s.link = gwipc.NewLink(cfg.Socket, gwipc.Handlers{
		OnVideo:       s.onHelperVideo,
		OnControl:     s.onHelperControl,
		OnCursorShape: s.cursor.onShape,
		OnCursorState: s.cursor.onState,
		OnStatus:      func(gwipc.Status) { s.pushHelperStatus() },
	}, log.With("component", "ipc"))
	return s, nil
}

// onHelperVideo は、キーフレームの SPS から profile-level-id を求めてから、映像を各ピアへ渡す。
func (s *Server) onHelperVideo(f *ipc.VideoFrame) {
	if f.Keyframe {
		if plid, ok := rtc.ProfileLevelID(f.Data); ok {
			s.mu.Lock()
			prev := s.plid
			if prev != plid {
				s.plid = plid
				if prev == "" {
					close(s.plidCh)
				}
			}
			s.mu.Unlock()
			if prev != plid {
				s.log.Info("映像の H.264 の profile-level-id（SPS から）", "profile_level_id", plid, "level", rtc.LevelName(plid), "previous", prev)
			}
		}
	}
	s.engine.WriteFrame(f)
}

// resetProfileLocked は profile-level-id と映像パラメータ を未確定に戻す（s.mu を持って呼ぶ）。
func (s *Server) resetProfileLocked() {
	if s.plid != "" {
		s.plid = ""
		s.plidCh = make(chan struct{})
	}
	s.videoInfo = nil
}

// profileLevelID は SPS から求めた profile-level-id を返す。未確定なら profileWait まで待ち、
// それでも分からなければ既定値（level 3.1）を返す。
func (s *Server) profileLevelID(ss *session) string {
	s.mu.Lock()
	plid, ch := s.plid, s.plidCh
	s.mu.Unlock()
	if plid == "" {
		t := time.NewTimer(s.profileWait)
		defer t.Stop()
		select {
		case <-ch:
		case <-t.C:
		case <-ss.ctx.Done():
		}
		s.mu.Lock()
		plid = s.plid
		s.mu.Unlock()
	}
	if plid == "" {
		ss.log.Warn("映像の SPS が届かないため、既定の profile-level-id で取り決めます", "profile_level_id", rtc.DefaultProfileLevelID)
		return rtc.DefaultProfileLevelID
	}
	return plid
}

// updateCapture は接続中のクライアントの数に合わせて、ヘルパーに画面の取得の開始・停止を求める。
func (s *Server) updateCapture() {
	s.captureMu.Lock()
	defer s.captureMu.Unlock()
	s.mu.Lock()
	want := s.clients > 0
	s.mu.Unlock()
	s.link.SetCapture(want)
}

func (s *Server) enroll(isAdmin bool, label string) (admin.Response, error) {
	tok, e, err := s.auth.IssueEnroll(isAdmin, label)
	if err != nil {
		return admin.Response{}, err
	}
	return admin.Response{Token: tok, Expires: e.Expires, URLs: s.auth.EnrollURLs(tok), RPID: s.cfg.RPID, Admin: isAdmin, Label: label}, nil
}

// Run は ctx が終わるまで HTTP サーバー・ヘルパー接続・管理用ソケットを動かす。
func (s *Server) Run(ctx context.Context) error {
	defer s.engine.Close()
	if s.ownAudit {
		defer s.audit.Close()
	}
	network := "tcp4"
	if s.plan.ListenIP.To4() == nil {
		network = "tcp6"
	}
	ln, err := net.Listen(network, s.cfg.Listen)
	if err != nil {
		s.admin.Close()
		return err
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	scheme := "http"
	if s.certs != nil {
		scheme = "https"
		// ハンドシェイクのたびに（1 秒に 1 回まで）ファイルの更新を確かめ、更新されていれば読み直す
		srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: s.certs.GetCertificate}
	}
	// ヘルパー接続と管理用ソケットは、画面共有のセッションを閉じ終えてから止める
	// （切断時の release_all をヘルパーへ届け、統計と監査ログを残すため）
	backCtx, stopBack := context.WithCancel(context.Background())
	defer stopBack()
	linkDone := make(chan struct{})
	go func() {
		defer close(linkDone)
		s.link.Run(backCtx)
	}()
	go s.admin.Serve(backCtx)
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		s.shutdown(srv)
		stopBack()
		select {
		case <-linkDone:
		case <-time.After(2 * time.Second):
		}
	}()
	recs := s.auth.Store.Records()
	admins := s.auth.Store.AdminCount()
	s.log.Info("待ち受け開始",
		"listen", scheme+"://"+ln.Addr().String()+"/",
		"origins", s.plan.Origins,
		"ice", s.engine.Addr(),
		"rp_id", s.cfg.RPID,
		"credentials", fmt.Sprintf("%s（%d 件、うち管理者 %d 件）", s.auth.Store.Path(), len(recs), admins),
		"audit_log", s.audit.Path(),
		"admin_socket", s.cfg.AdminSocket,
		"allow_hosts", s.cfg.AllowHosts,
		"socket", s.cfg.Socket)
	if admins == 0 {
		s.log.Warn("管理者のパスキーが未登録です。`gateway enroll --admin` で登録用 URL を発行してください")
	}
	if s.cfg.OnListening != nil {
		s.cfg.OnListening()
	}
	if s.certs != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-shutdownDone // Serve は Shutdown の開始と同時に戻るので、終了処理の完了を待つ
	return nil
}

// shutdownWait は終了時に画面共有のセッションを閉じ終えるまで待つ上限。
const shutdownWait = 3 * time.Second

// shutdown は新しい接続の受け付けを止め、接続中の画面共有を閉じ（統計・ピアの終了・切断時の release_all）、
// それが終わるまで待つ。WebSocket は Hijack されているので http.Server.Shutdown では閉じない。
func (s *Server) shutdown(srv *http.Server) {
	s.log.Info("終了します。接続中のセッションを閉じます")
	s.link.BeginShutdown()
	s.mu.Lock()
	s.closing = true
	cur := s.cur
	s.mu.Unlock()
	if cur != nil {
		cur.end("gateway_shutdown")
		cur.send(signalMsg{Type: "error", Message: "ゲートウェイを停止します", Code: "shutdown"})
	}
	s.closeSession(nil)
	shCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	_ = srv.Shutdown(shCtx)
	cancel()
	done := make(chan struct{})
	go func() {
		s.sessions.Wait()
		close(done)
	}()
	select {
	case <-done:
		s.log.Info("セッションを閉じました")
	case <-time.After(shutdownWait):
		s.log.Warn("セッションの終了を待ちきれませんでした")
	}
}

// 静的ファイル。public は未認証でも配信する（ログイン画面に必要なものだけ）
var (
	publicFiles  = map[string]string{"/login.js": "login.js", "/webauthn.js": "webauthn.js", "/style.css": "style.css"}
	privateFiles = map[string]string{"/app.js": "app.js", "/admin.js": "admin.js", "/keyinput.js": "keyinput.js", "/touch.js": "touch.js", "/cursor.js": "cursor.js", "/sdp.js": "sdp.js"}
)

// Handler は HTTP ハンドラを返す（テストからも使う）。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.auth.Register(mux)
	mux.HandleFunc("POST /api/settings/confirm", s.auth.Post(s.handleSettings(false)))
	mux.HandleFunc("POST /api/settings/revert", s.auth.Post(s.handleSettings(true)))
	mux.HandleFunc("GET /ws", s.handleWS)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.SessionFromRequest(r); ok {
			s.serveFile(w, r, "index.html")
			return
		}
		s.serveFile(w, r, "login.html") // 未認証時はログイン画面だけ
	})
	mux.HandleFunc("GET /enroll", func(w http.ResponseWriter, r *http.Request) { s.serveFile(w, r, "login.html") })
	mux.HandleFunc("GET /admin", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.auth.SessionFromRequest(r); !ok {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.serveFile(w, r, "admin.html")
	})
	for p, f := range publicFiles {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) { s.serveFile(w, r, f) })
	}
	for p, f := range privateFiles {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
			if _, ok := s.auth.SessionFromRequest(r); !ok {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			s.serveFile(w, r, f)
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// DNS リバインディング対策: Host が待ち受けアドレス・localhost・明示的に許可した名前でなければ拒否
		if !s.plan.Hosts[r.Host] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, name string) {
	f, err := os.Open(filepath.Join(s.cfg.WebDir, name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// ---- ヘルパー → クライアント ----

func (s *Server) onHelperControl(c *ipc.Control) {
	switch c.Kind {
	case ipc.CtrlVideoInfo:
		s.mu.Lock()
		cp := *c
		prev := s.videoInfo
		s.videoInfo = &cp
		s.mu.Unlock()
		if prev == nil || prev.Width != cp.Width || prev.Height != cp.Height || prev.FPS != cp.FPS || prev.Encoder != cp.Encoder {
			s.log.Info("ヘルパーの映像パラメータ", "size", fmt.Sprintf("%dx%d", c.Width, c.Height), "fps", c.FPS, "encoder", c.Encoder)
		}
		s.sendToClient(videoInfoMsg(c))
	case ipc.CtrlInputEcho:
		s.sendToClient(map[string]any{"type": "input_echo", "text": c.Text})
	case ipc.CtrlTextMethod:
		s.mu.Lock()
		cp := *c
		prev := s.textMethod
		s.textMethod = &cp
		s.textMethodNow.Store(cp.Method)
		cur := s.cur
		s.mu.Unlock()
		s.log.Info("確定文字列の入れ方", "method", c.Method, "methods", c.Methods)
		if prev == nil || prev.Method != c.Method {
			// 切り替え（IBus ⇄ クリップボード）を時刻つきで残す。セッションの始まりの最初の通知では previous は空
			rec := map[string]any{"method": c.Method, "previous": ""}
			if prev != nil {
				rec["previous"] = prev.Method
			}
			if cur != nil {
				rec["session"], rec["conn"] = audit.Ref(cur.sid), cur.conn
			}
			s.audit.Write("text_method", rec)
		}
		s.sendToClient(textMethodMsg(c))
	case ipc.CtrlScrollPref:
		s.mu.Lock()
		cp := *c
		s.scrollPref = &cp
		s.mu.Unlock()
		s.log.Info("ホストのスクロールの向き", "natural", *c.Natural)
		s.sendToClient(scrollPrefMsg(c))
	case ipc.CtrlCursorMode:
		s.log.Info("カーソルの描き方", "mode", c.Mode, "modes", c.Modes)
		s.cursor.onMode(c)
	case ipc.CtrlIMEReverted:
		// ホストの入力ソース（IBus のグローバルエンジン）が外から変えられていて、ヘルパーが y2-remote-commit に戻した。
		// クライアントは、接続ごとに一度だけ、手元の IME を使うよう知らせる
		s.log.Info("ヘルパーがホストの入力ソースを戻したことをクライアントへ知らせます")
		s.sendToClient(map[string]any{"type": "ime_reverted"})
	}
}

// cursorTarget は今のクライアントのピアを返す（いなければ nil）。
func (s *Server) cursorTarget() cursorTarget {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur == nil {
		return nil
	}
	if p := cur.peer(); p != nil {
		return p
	}
	return nil
}

func scrollPrefMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "scroll_pref", "natural": *c.Natural}
}

func textMethodMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "text_method", "method": c.Method, "methods": c.Methods}
}

func videoInfoMsg(c *ipc.Control) map[string]any {
	return map[string]any{"type": "video_info", "width": c.Width, "height": c.Height, "fps": c.FPS, "encoder": c.Encoder}
}

func (s *Server) helperStatusMsg() map[string]any {
	st := s.link.Status()
	caps := st.Hello.Capabilities
	if caps == nil {
		caps = []string{}
	}
	return map[string]any{"type": "helper", "connected": st.Connected, "platform": st.Hello.Platform, "capabilities": caps}
}

func (s *Server) pushHelperStatus() {
	if !s.link.Status().Connected {
		s.mu.Lock()
		s.resetProfileLocked()
		s.textMethod = nil
		s.textMethodNow.Store("")
		s.scrollPref = nil
		s.mu.Unlock()
		s.cursor.reset()
	}
	s.sendToClient(s.helperStatusMsg())
}

func (s *Server) sendToClient(v any) {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur != nil && cur.peer() != nil {
		cur.peer().SendControl(v)
	}
}

// ---- セッション ----

// session は 1 クライアント（WebSocket + PeerConnection）。同時に有効なのは 1 つだけ。
type session struct {
	sid    string // ログインセッション ID（監査ログには audit.Ref で書く）
	ws     *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	log    *slog.Logger

	mu sync.Mutex
	p  *rtc.Peer

	// 切断の理由の記録（監査ログの client_connected / client_disconnected）
	conn        string    // 接続の識別子（開始と終了の記録の対応づけ用。ログインセッションとは別）
	remote      string    // クライアントのアドレス
	started     time.Time // WebSocket を受け付けた時刻
	endReason   string    // ゲートウェイが検出した理由（最初のものを残す）
	clientClose string    // クライアントが知らせた、自分から切断する理由（close_*）
	connectWhy  string    // クライアントが知らせた、接続を始めた理由（connect_*）
	lastEvent   string    // クライアントの最後の出来事（page_hidden など）
	lastEventAt time.Time
	peerState   string // WebRTC の接続状態（最後のもの）
	iceState    string // ICE の接続状態（最後のもの）
	wsClose     int    // WebSocket の終了コード（クライアントからの close。なければ -1）
}

// end は、ゲートウェイが検出した切断の理由を記録する（最初に記録した理由を残す）。
func (ss *session) end(reason string) {
	ss.mu.Lock()
	if ss.endReason == "" {
		ss.endReason = reason
	}
	ss.mu.Unlock()
}

// clientEvent は、クライアントが知らせた出来事を記録する。
func (ss *session) clientEvent(ev string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	switch {
	case rtc.IsCloseEvent(ev):
		if ss.clientClose == "" {
			ss.clientClose = ev
		}
	case strings.HasPrefix(ev, "connect_"):
		ss.connectWhy = ev
	}
	ss.lastEvent, ss.lastEventAt = ev, time.Now()
}

// disconnectRecord は、切断の記録（監査ログの client_disconnected）の内容を作る。
// reason は、クライアントが知らせた理由があれば "client:" とその理由、なければゲートウェイが検出した理由。
func (ss *session) disconnectRecord(now time.Time) map[string]any {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	reason := ss.endReason
	if ss.clientClose != "" {
		reason = "client:" + strings.TrimPrefix(ss.clientClose, "close_")
	}
	if reason == "" {
		reason = "unknown"
	}
	rec := map[string]any{
		"session": audit.Ref(ss.sid), "conn": ss.conn, "remote": ss.remote,
		"started":    ss.started.UTC().Format(time.RFC3339Nano),
		"ended":      now.UTC().Format(time.RFC3339Nano),
		"duration_s": math.Round(now.Sub(ss.started).Seconds()*10) / 10,
		"reason":     reason, "gateway_reason": ss.endReason,
		"peer_state": ss.peerState, "ice_state": ss.iceState,
	}
	if ss.wsClose >= 0 {
		rec["ws_close_code"] = ss.wsClose
	}
	if ss.connectWhy != "" {
		rec["connect_reason"] = ss.connectWhy
	}
	if ss.lastEvent != "" {
		rec["last_client_event"] = ss.lastEvent
		rec["last_client_event_ago_s"] = math.Round(now.Sub(ss.lastEventAt).Seconds()*10) / 10
	}
	return rec
}

// wsEndReason は、WebSocket の読み取りの終わり方から切断の理由を決める。
// クライアントが閉じたとき（close フレーム）は終了コードを記録し、理由の文字列が ClientEvents の close_* ならそれも記録する。
func (ss *session) wsEndReason(err error) {
	if ss.ctx.Err() != nil {
		ss.end("canceled") // 先に理由を記録してから止めている（置き換え・失効・停止・WebRTC の終了など）
		return
	}
	if code := websocket.CloseStatus(err); code != -1 {
		var ce websocket.CloseError
		ss.mu.Lock()
		ss.wsClose = int(code)
		ss.mu.Unlock()
		if errors.As(err, &ce) && rtc.IsCloseEvent(ce.Reason) {
			ss.clientEvent(ce.Reason)
		}
		ss.end("ws_closed")
		return
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		ss.end("ws_eof") // close フレームなしに TCP が切れた
		return
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		ss.end("ws_timeout")
		return
	}
	ss.end("ws_error")
}

func (ss *session) peer() *rtc.Peer {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.p
}

func (ss *session) send(v any) {
	ctx, cancel := context.WithTimeout(ss.ctx, 5*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, ss.ws, v); err != nil {
		ss.end("ws_write_failed")
		ss.cancel()
	}
}

// closeSession は現在のセッションを閉じる。only が非 nil ならそのセッションが現在のものである場合だけ閉じる。
func (s *Server) closeSession(only *session) {
	s.mu.Lock()
	cur := s.cur
	if cur == nil || (only != nil && cur != only) {
		s.mu.Unlock()
		return
	}
	s.cur = nil
	s.mu.Unlock()
	cur.cancel()
}

// onSessionRevoked はログインセッションの失効（ログアウト・資格情報削除・期限切れ）で接続中の画面共有を切る。
func (s *Server) onSessionRevoked(id string) {
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	if cur != nil && cur.sid == id {
		cur.log.Info("ログインセッションが失効したため切断します")
		cur.end("session_revoked")
		go func() {
			cur.send(signalMsg{Type: "error", Message: "ログインセッションが失効しました", Code: "unauthenticated"})
			cur.cancel()
		}()
	}
}

type signalMsg struct {
	Type      string                   `json:"type"`
	SDP       string                   `json:"sdp,omitempty"`
	Candidate *webrtc.ICECandidateInit `json:"candidate,omitempty"`
	Message   string                   `json:"message,omitempty"`
	Code      string                   `json:"code,omitempty"`
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	// Origin は許可 Origin と完全一致すること、かつ有効なログインセッションがあること
	origin := r.Header.Get("Origin")
	if !s.auth.OriginAllowed(origin) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	sess, ok := s.auth.SessionFromRequest(r)
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	u, err := url.Parse(origin)
	if err != nil {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	// Origin は上で完全一致を確認済み。Host が :443 付きのときライブラリ既定の比較が一致しないため明示する
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{u.Host}})
	if err != nil {
		return
	}
	ws.SetReadLimit(64 << 10)
	ctx, cancel := context.WithCancel(r.Context())
	conn := newConnID()
	ss := &session{sid: sess.ID, ws: ws, ctx: ctx, cancel: cancel, conn: conn, remote: r.RemoteAddr,
		started: time.Now(), wsClose: -1,
		log: s.log.With("client", r.RemoteAddr, "session", audit.Ref(sess.ID), "conn", conn)}

	// 新しい接続の認証が済んでから既存セッションを置き換える（リロード時に古い接続が残っても操作できるように）
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		cancel()
		ws.Close(websocket.StatusGoingAway, "ゲートウェイを停止します")
		return
	}
	s.sessions.Add(1)
	old := s.cur
	s.cur = ss
	s.clients++
	if s.clients == 1 {
		// 画面の取得を新たに始める。前回の取得の SPS と映像パラメータは使わない
		s.resetProfileLocked()
	}
	s.mu.Unlock()
	s.updateCapture()
	// 確定文字列の入れ方の切り替えはセッションの間だけ有効。新しいセッションでは既定（端末の既定値 client-text-method）に戻す
	if s.link != nil && s.link.Status().Hello.Has(ipc.CapTextMethodSelect) {
		// 前のセッションで知らされた方法は使わない（ヘルパーの応答の text_method で改めて知る）
		s.mu.Lock()
		s.textMethod = nil
		s.textMethodNow.Store("")
		s.mu.Unlock()
		if err := s.link.Send(&ipc.Control{Kind: ipc.CtrlSetTextMethod, Method: s.liveNow().Client.TextMethod}); err != nil {
			ss.log.Warn("確定文字列の入れ方を既定に戻せません", "err", err)
		}
	}
	if old != nil {
		old.log.Info("新しいクライアントが接続したため、既存セッションを閉じます")
		s.audit.Write("session_replaced", map[string]any{"old_session": audit.Ref(old.sid), "new_session": audit.Ref(ss.sid), "remote": r.RemoteAddr,
			"old_conn": old.conn, "new_conn": ss.conn})
		old.end("replaced")
		old.send(signalMsg{Type: "error", Message: "別のクライアントが接続したため切断しました", Code: "replaced"})
		old.cancel()
	}
	ss.log.Info("クライアント接続")
	s.audit.Write("client_connected", map[string]any{"session": audit.Ref(ss.sid), "conn": conn, "remote": r.RemoteAddr,
		"started": ss.started.UTC().Format(time.RFC3339Nano)})

	defer func() {
		cancel()
		s.closeSession(ss)
		if p := ss.peer(); p != nil {
			ss.log.Info("セッションの統計", "stats", p.Stats())
			p.Close() // input の押下状態が残っていれば release_all をヘルパーへ送る
		}
		rec := ss.disconnectRecord(time.Now())
		if p := ss.peer(); p != nil {
			rec["input"] = p.InputCounts() // 経路別の件数と文字数だけ（中身・時刻・キーの種類は残さない）
		}
		s.audit.Write("client_disconnected", rec)
		ss.log.Info("クライアント切断", "reason", rec["reason"], "gateway_reason", rec["gateway_reason"],
			"duration_s", rec["duration_s"], "last_client_event", rec["last_client_event"])
		s.mu.Lock()
		s.clients--
		s.mu.Unlock()
		s.updateCapture()
		s.sessions.Done() // 終了処理はここまで待つ（WebSocket の終了ハンドシェイクは待たない）
		ws.Close(websocket.StatusNormalClosure, "")
	}()
	go s.watchSession(ss)

	for {
		var m signalMsg
		if err := wsjson.Read(ctx, ws, &m); err != nil {
			ss.wsEndReason(err)
			return
		}
		switch m.Type {
		case "offer":
			if ss.peer() != nil {
				ss.end("duplicate_offer")
				ss.send(signalMsg{Type: "error", Message: "offer は 1 セッションにつき 1 回です"})
				return
			}
			// SDP は認証済みの /ws からだけ受け付ける（DTLS の束縛。docs/ARCHITECTURE.md）
			if err := s.startPeer(ss, m.SDP); err != nil {
				ss.log.Warn("offer の処理に失敗", "err", err)
				ss.end("offer_failed")
				ss.send(signalMsg{Type: "error", Message: "offer を処理できません"})
				return
			}
		case "candidate":
			p := ss.peer()
			if p == nil || m.Candidate == nil {
				ss.end("bad_candidate")
				return
			}
			ss.log.Debug("クライアントの ICE 候補", "candidate", m.Candidate.Candidate)
			if err := p.AddCandidate(*m.Candidate); err != nil {
				ss.log.Debug("ICE 候補を追加できません", "err", err)
			}
		default:
			ss.log.Warn("未知のシグナリングメッセージ。切断します", "type", m.Type)
			ss.end("bad_signal")
			return
		}
	}
}

// watchSession は接続中もログインセッションの有効性を確かめ（無効なら切断）、統計をクライアントへ送る。
// 接続中は利用中とみなし、確認のたびにアイドル期限を延ばす（12 時間の絶対期限は延びない）。
func (s *Server) watchSession(ss *session) {
	stats := time.NewTicker(2 * time.Second)
	check := time.NewTicker(30 * time.Second)
	defer stats.Stop()
	defer check.Stop()
	// 無操作の切断（IdleTimeout が 0 なら見張らない）
	live := s.liveNow()
	idle := &idleWatch{timeout: live.IdleTimeout, warn: live.IdleWarn}
	var idleTick <-chan time.Time
	if idle.timeout > 0 {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		idleTick = t.C
	}
	for {
		select {
		case <-ss.ctx.Done():
			return
		case now := <-idleTick:
			if s.checkIdle(ss, idle, now) {
				return
			}
		case <-check.C:
			if _, ok := s.auth.Sessions.Get(ss.sid); !ok {
				ss.log.Info("ログインセッションの期限が切れたため切断します")
				ss.end("session_expired")
				ss.send(signalMsg{Type: "error", Message: "ログインセッションの期限が切れました", Code: "unauthenticated"})
				ss.cancel()
				return
			}
		case <-stats.C:
			if p := ss.peer(); p != nil {
				st := p.Stats()
				p.SendControl(map[string]any{"type": "stats", "video_dropped": st.VideoDropped,
					"motion_dropped": st.MotionDropped, "input_dropped": st.InputDropped, "seq_errors": st.SeqErrors})
			}
		}
	}
}

// checkIdle は、無操作の時間を確かめ、予告・取り消し・切断をする。切断したら true。
// 最後の入力は、ピアがあればその最後の入力、なければ（WebRTC の確立前）接続を受け付けた時刻から数える
func (s *Server) checkIdle(ss *session, w *idleWatch, now time.Time) bool {
	p := ss.peer()
	last := ss.started
	if p != nil && p.LastInput().After(last) {
		last = p.LastInput()
	}
	act, remaining := w.step(now, last)
	switch act {
	case idleWarn:
		ss.log.Info("無操作のため、まもなく切断することをクライアントへ予告します", "remaining_s", math.Ceil(remaining.Seconds()))
		if p != nil {
			p.SendControl(idleWarningMsg(remaining, w.timeout))
		}
	case idleClear:
		ss.log.Info("予告の後に入力があったため、無操作の切断を取り消しました")
		if p != nil {
			p.SendControl(map[string]any{"type": "idle_cleared"})
		}
	case idleExpire:
		ss.log.Info("無操作のため切断します", "idle_timeout", w.timeout.String())
		ss.end("idle") // 監査ログの client_disconnected の reason・gateway_reason は idle
		ss.send(signalMsg{Type: "error", Message: "操作がなかったため切断しました（" + idleMinutes(w.timeout) + "）", Code: "idle"})
		ss.cancel()
		return true
	}
	return false
}

// newConnID は接続の識別子（16 進 8 桁の乱数）を作る。
func newConnID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) startPeer(ss *session, offer string) error {
	ref := audit.Ref(ss.sid)
	var p *rtc.Peer
	plid := s.profileLevelID(ss)
	ss.log.Info("H.264 の取り決めに使う profile-level-id", "profile_level_id", plid, "level", rtc.LevelName(plid))
	p, err := s.engine.NewPeerH264(plid, s.link, ss.log, rtc.Hooks{
		OnCandidate: func(c webrtc.ICECandidateInit) { ss.send(signalMsg{Type: "candidate", Candidate: &c}) },
		OnState: func(st webrtc.PeerConnectionState) {
			ss.mu.Lock()
			ss.peerState = st.String()
			ss.mu.Unlock()
			switch st {
			case webrtc.PeerConnectionStateFailed:
				ss.end("webrtc_failed") // ICE の応答が途絶えた（アプリの切り替えで止まった、回線が切れたなど）
				ss.cancel()
			case webrtc.PeerConnectionStateClosed:
				ss.end("webrtc_closed") // DTLS が閉じられた（クライアントの pc.close など）
				ss.cancel()
			}
		},
		OnICEState: func(st webrtc.ICEConnectionState) {
			ss.mu.Lock()
			ss.iceState = st.String()
			ss.mu.Unlock()
		},
		TextMethod: func() string {
			m, _ := s.textMethodNow.Load().(string)
			return m
		},
		OnClientEvent: func(ev string) {
			ss.clientEvent(ev)
			if !rtc.IsCloseEvent(ev) {
				// 接続の理由とページの表示の変化（切断の理由は client_disconnected に含める）
				s.audit.Write("client_event", map[string]any{"session": ref, "conn": ss.conn, "name": ev})
			}
		},
		OnControlOpen: func() {
			p.SendControl(s.helperStatusMsg())
			s.mu.Lock()
			vi := s.videoInfo
			s.mu.Unlock()
			if vi != nil {
				p.SendControl(videoInfoMsg(vi))
			}
			s.mu.Lock()
			tm := s.textMethod
			s.mu.Unlock()
			if tm != nil {
				p.SendControl(textMethodMsg(tm))
			}
			s.mu.Lock()
			sp := s.scrollPref
			s.mu.Unlock()
			if sp != nil {
				p.SendControl(scrollPrefMsg(sp))
			}
			s.cursor.controlOpen()
		},
		OnCursorOpen: s.cursor.cursorOpen,
		OnReleaseAll: func(reason string) {
			s.audit.Write("release_all", map[string]any{"session": ref, "reason": reason})
		},
		OnDTLS: func(remote, offered string, match bool) {
			// 確立した DTLS のリモート証明書のフィンガープリントをログインセッションと紐付けて残す
			s.audit.Write("dtls_connected", map[string]any{"session": ref, "remote_fingerprint": remote, "offer_fingerprint": offered, "match": match})
		},
	})
	if err != nil {
		return err
	}
	ss.mu.Lock()
	ss.p = p
	ss.mu.Unlock()

	answer, err := p.HandleOffer(offer)
	if err != nil {
		return err
	}
	ss.send(signalMsg{Type: "answer", SDP: answer})
	return nil
}
