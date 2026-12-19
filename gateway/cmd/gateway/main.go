// gateway は y2-remote のゲートウェイ。ブラウザとの WebRTC と、ヘルパーとの IPC を仲介する。
// 画面取得や入力注入の権限は持たない。
//
// 使い方:
//
//	gateway [フラグ]                         ゲートウェイを起動する
//	gateway enroll [--admin] [--label 名前]  起動中のゲートウェイに登録トークンを発行させる
//	gateway check-idle [-idle-timeout 時間]  無操作の切断の時間を確かめる
//
// 設定ファイル（docs/CONFIGURATION.md）：/etc/y2-remote/gateway.conf、~/.config/y2-remote/gateway.conf の順に読み、
// コマンドラインのフラグが上書きする。-config <パス> ならそのファイルだけ、-config none なら読まない。
// -listen と -ice-ip のホストに tailscale と書くと、起動時に `tailscale ip -4` の IPv4 アドレスを使う。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/audit"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/gateway/internal/settings"
	"github.com/jyz002xyz/y2-remote/gateway/internal/tlscert"
	"github.com/jyz002xyz/y2-remote/ipc"
	"github.com/jyz002xyz/y2-remote/ipc/conffile"
)

// defaultWebDir は静的クライアントの既定の置き場所。パッケージでは -ldflags "-X main.defaultWebDir=/usr/share/y2-remote/web"
// で置き換える（ソースから動かすときはリポジトリの web）。
var defaultWebDir = "web"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "enroll" {
		os.Exit(runEnroll(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "check-idle" {
		os.Exit(runCheckIdle(os.Args[2:]))
	}
	os.Exit(runGateway())
}

func defaultPaths() (sock, adminSock string) {
	sock, err := ipc.DefaultSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	adminSock, err = ipc.DefaultAdminSocketPath()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	return sock, adminSock
}

func runGateway() int {
	defSock, defAdmin := defaultPaths()
	listen := flag.String("listen", "127.0.0.1:8443", "HTTP/WebSocket の待ち受け（ループバックか Tailscale のアドレス帯の IP:ポート。ループバック以外は -tls-cert/-tls-key が必須）")
	icePort := flag.Int("ice-port", 8444, "ICE（UDP/TCP）のポート")
	iceIP := flag.String("ice-ip", "", "ICE で使う IP（ループバックか Tailscale のアドレス帯。未指定なら -listen の IP。その IP のホスト候補だけを出す）")
	web := flag.String("web", defaultWebDir, "静的クライアントのディレクトリ")
	flag.String(conffile.FlagName, "", "設定ファイル（指定するとそのファイルだけを読む。none で読まない。既定は "+strings.Join(conffile.Paths("gateway"), " と ")+"）")
	hostLayout := flag.String("host-layout", server.DefaultHostLayout, "ホストのキー配列（us または jp）。鍵入力の欄で、文字をキーに直すときに使う")
	sock := flag.String("socket", defSock, "ヘルパーの IPC ソケット")
	adminSock := flag.String("admin-socket", defAdmin, "管理用ソケット（gateway enroll が使う）")
	rpID := flag.String("rp-id", "localhost", "WebAuthn の RP ID（localhost のときは http://localhost:<ポート> で開く）")
	rpName := flag.String("rp-name", "y2-remote", "WebAuthn の RP 表示名")
	tlsCert := flag.String("tls-cert", tlscert.DefaultCert, "TLS 証明書（ループバック以外の待ち受けでは常に使う。ループバックでは明示したときだけ TLS にする。更新は自動で読み直す）")
	tlsKey := flag.String("tls-key", tlscert.DefaultKey, "TLS 秘密鍵（"+tlscert.Group+" グループで読めること）")
	credDir := flag.String("cred-dir", "", "資格情報の置き場所（既定 $XDG_CONFIG_HOME/y2-remote/credentials）")
	auditPath := flag.String("audit-log", "", "監査ログ（既定 $XDG_STATE_HOME/y2-remote/audit.log）")
	debug := flag.Bool("debug", false, "デバッグログを出す")
	idleTimeout := flag.Duration("idle-timeout", server.DefaultIdleTimeout, "クライアントからの入力（ポインタの移動を含む）がこの時間ないとき接続を切る（0 で切らない。最小 "+server.MinIdleTimeout.String()+"）")
	idleWarn := flag.Duration("idle-warn", server.DefaultIdleWarn, "無操作で切る前に、どれだけ前からクライアントへ予告するか（-idle-timeout の半分より長ければ半分にする）")
	var allowHosts multiFlag
	flag.Var(&allowHosts, "allow-host", "待ち受けアドレスと localhost に加えて許可する Host 名（複数指定可。serve 構成では MagicDNS 名で Origin は https://<名前>。直接 TLS では https://<名前>:<ポート>）")
	// 端末ごとの設定の既定値（端末で変えていない項目に使う。docs/SETTINGS.md）
	flag.Bool("client-low-latency", server.DefaultClientDefaults.LowLatency, "端末の既定値：低遅延の再生")
	flag.Bool("client-cursor-local", server.DefaultClientDefaults.CursorLocal, "端末の既定値：ホストのカーソルを手元で描く")
	flag.Bool("client-hud-details", server.DefaultClientDefaults.HUDDetails, "端末の既定値：HUD の詳細を開いておく")
	flag.String("client-text-method", server.DefaultClientDefaults.TextMethod, "端末の既定値：確定文字列の入れ方（ibus または clipboard。接続ごとにこれに戻す）")
	trial := flag.Duration("settings-trial", settings.DefaultTrial, "再起動が要る設定の変更を、確定がなければ元に戻すまでの時間（"+settings.MinTrial.String()+"〜"+settings.MaxTrial.String()+"）")

	// ログの段階は設定ファイルとフラグを読んだ後に決める（それより前の誤りも記録できるよう、先に作る）
	var level slog.LevelVar
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: &level}))

	// 設定の変更を書くファイルと、確定待ちの状態（設定ファイルを読む前に決める。読めなくても確定待ちなら元に戻せるように）
	writePath, layerSpecs := configLayers()
	stateDir, err := settings.StateDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "起動を拒否しました:", err)
		return 2
	}
	var aud *audit.Log
	defer func() {
		if aud != nil {
			aud.Close()
		}
	}()
	restartCh := make(chan struct{}, 1)
	var cancelRun context.CancelFunc = func() {}
	requestRestart := func() {
		select {
		case restartCh <- struct{}{}:
		default:
		}
		cancelRun()
	}
	mopt := settings.Options{
		WritePath: writePath, StateDir: stateDir, Trial: settings.DefaultTrial, Version: version,
		Audit: func(ev string, f map[string]any) {
			if aud != nil {
				aud.Write(ev, f)
			}
		},
		ResolveTailscale: resolveTailscale,
		LoadCert:         func(c, k string) error { _, err := tlscert.Load(c, k, time.Now()); return err },
		Restart:          requestRestart,
		Log:              log.With("component", "settings"),
	}
	// fail は起動の失敗を扱う。確定待ちの変更があれば元に戻して起動し直す
	var mgr *settings.Manager
	fail := func(code int, msg string, err error) int {
		log.Error(msg, "err", err)
		if mgr == nil {
			mgr = settings.New(mopt)
			mgr.Begin()
		}
		if mgr.StartFailed(fmt.Errorf("%s: %w", msg, err)) {
			return reexec(log)
		}
		return code
	}
	openAudit := func() error {
		if aud != nil {
			return nil
		}
		p := *auditPath
		if p == "" {
			if p, err = audit.DefaultPath(); err != nil {
				return err
			}
		}
		aud, err = audit.Open(p)
		return err
	}

	confFiles, err := conffile.Load(flag.CommandLine, "gateway", os.Args[1:])
	if err != nil {
		_ = openAudit()
		return fail(2, "起動を拒否しました", err)
	}
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "余分な引数があります: %v\n", flag.Args())
		return 2
	}
	if *debug {
		level.Set(slog.LevelDebug)
	}
	if err := settings.ValidateTrial(*trial); err != nil {
		fmt.Fprintln(os.Stderr, "起動を拒否しました:", err)
		return 2
	}
	if err := openAudit(); err != nil {
		fmt.Fprintln(os.Stderr, "起動を拒否しました（監査ログ）:", err)
		return 1
	}
	log.Info("設定ファイル", "files", confFiles)

	// 値の層（既定・設定ファイル・コマンドライン）から、設定の管理を作る
	mopt.Trial = *trial
	mopt.Defaults = map[string]string{}
	for _, k := range settings.Keys() {
		if f := flag.Lookup(k); f != nil {
			mopt.Defaults[k] = f.DefValue
		}
	}
	mopt.Defaults["allow-host"] = ""
	if mopt.Layers, err = readLayers(layerSpecs); err != nil {
		return fail(2, "起動を拒否しました", err)
	}
	mopt.Layers = append(mopt.Layers, settings.Layer{Source: settings.SourceCommandLine,
		Values: conffile.CommandLineValues(os.Args[1:], map[string]bool{"debug": true, "client-low-latency": true, "client-cursor-local": true, "client-hud-details": true})})
	mgr = settings.New(mopt)
	if mgr.Begin() == settings.StartRestart {
		return reexec(log)
	}
	for _, k := range []string{"client-text-method", "host-layout"} {
		if err := settings.ValidateValue(k, flag.Lookup(k).Value.String()); err != nil {
			return fail(2, "起動を拒否しました", fmt.Errorf("-%s: %w", k, err))
		}
	}

	if *listen, err = resolveTailscale(*listen, true); err != nil {
		return fail(1, "起動できません（-listen）", err)
	}
	if *iceIP, err = resolveTailscale(*iceIP, false); err != nil {
		return fail(1, "起動できません（-ice-ip）", err)
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	*tlsCert, *tlsKey = tlsFiles(*listen, *tlsCert, *tlsKey, explicit["tls-cert"] || explicit["tls-key"])

	idleT, idleW, err := server.EffectiveIdle(*idleTimeout, *idleWarn)
	if err != nil {
		return fail(1, "起動を拒否しました", err)
	}
	log.Info("無操作の切断", "setting", server.DescribeIdle(idleT, idleW))
	if fi, err := os.Stat(*web); err != nil || !fi.IsDir() {
		log.Error("web ディレクトリが見つかりません（-web で指定）", "path", *web)
		return 1
	}

	s, err := server.New(server.Config{
		Listen: *listen, ICEPort: *icePort, ICEIP: *iceIP, WebDir: *web, Socket: *sock, AdminSocket: *adminSock,
		AllowHosts: allowHosts, RPID: *rpID, RPName: *rpName, TLSCert: *tlsCert, TLSKey: *tlsKey,
		CredDir: *credDir, Audit: aud,
		IdleTimeout: idleT, IdleWarn: idleW, HostLayout: *hostLayout,
		OnListening:  mgr.Listening,
		Settings:     settingsHooks{mgr, requestRestart},
		AdminHandler: mgr.Handle,
	}, log)
	if err != nil {
		return fail(1, "起動を拒否しました", err)
	}
	mgr.Attach(s, s)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelRun = cancel
	runErr := s.Run(ctx)
	select {
	case <-restartCh:
		if runErr != nil {
			log.Warn("再起動の前の停止で誤りがありました", "err", runErr)
		}
		if aud != nil {
			aud.Close()
			aud = nil
		}
		return reexec(log)
	default:
	}
	if runErr != nil {
		return fail(1, "終了", runErr)
	}
	return 0
}

// version は status に出す版（パッケージでは -ldflags "-X main.version=…" で置き換える）。
var version = "dev"

// settingsHooks は、クライアントからの確定・取り消しを設定の管理につなぐ。
type settingsHooks struct {
	m       *settings.Manager
	restart func()
}

func (h settingsHooks) TrialDeadline() (time.Time, bool) { return h.m.TrialDeadline() }
func (h settingsHooks) Confirm(by string) error          { return h.m.Confirm(by) }

func (h settingsHooks) RevertAndRestart(by string) error {
	if err := h.m.Revert(by); err != nil {
		return err
	}
	// HTTP の応答を返してから再起動する
	time.AfterFunc(300*time.Millisecond, h.restart)
	return nil
}

// layerSpec は読む設定ファイルとその層の名前。
type layerSpec struct{ source, path string }

// configLayers は、読む設定ファイル（層）と、設定の変更を書くファイルを返す（conffile.Load と同じ規則）。
func configLayers() (writePath string, specs []layerSpec) {
	if p, ok := conffile.ExplicitPath(os.Args[1:]); ok {
		if p == conffile.None || p == "" {
			return "", nil
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		return p, []layerSpec{{settings.SourceFile, p}}
	}
	paths := conffile.Paths("gateway")
	specs = append(specs, layerSpec{settings.SourceSystem, paths[0]})
	if len(paths) > 1 {
		specs = append(specs, layerSpec{settings.SourceUser, paths[1]})
		writePath = paths[1]
	}
	return writePath, specs
}

func readLayers(specs []layerSpec) ([]settings.Layer, error) {
	var out []settings.Layer
	for _, sp := range specs {
		entries, err := conffile.ParseFile(sp.path)
		if err != nil {
			return nil, err
		}
		l := settings.Layer{Source: sp.source, Path: sp.path, Values: map[string][]string{}}
		for _, e := range entries {
			l.Values[e.Key] = append(l.Values[e.Key], e.Value)
		}
		out = append(out, l)
	}
	return out, nil
}

// ExitRestartFailed は、自分を実行し直せなかったときの終了コード（ユーザーユニットの Restart=always が起動し直す）。
const ExitRestartFailed = 75

// reexec は、同じプロセスのまま自分を実行し直す（設定ファイルを読み直す。PID が変わらないので systemd のユニットは動いたまま）。
func reexec(log *slog.Logger) int {
	if d, err := time.ParseDuration(os.Getenv("Y2_TEST_RESTART_DELAY")); err == nil && d > 0 && d <= 10*time.Second {
		// 試験用：新しい設定で起動する前に待つ（その間に試験がポートをふさぐ）
		log.Info("再起動の前に待ちます（Y2_TEST_RESTART_DELAY）", "delay", d)
		time.Sleep(d)
	}
	exe, err := os.Executable()
	if err == nil {
		log.Info("ゲートウェイを起動し直します")
		err = syscall.Exec(exe, os.Args, os.Environ())
	}
	log.Error("ゲートウェイを起動し直せません。終了してユーザーユニットに起動し直させます", "err", err, "exit", ExitRestartFailed)
	return ExitRestartFailed
}

// tailscaleCmd は Tailscale の IPv4 アドレスを得るコマンド（試験で置き換える）。
var tailscaleCmd = []string{"tailscale", "ip", "-4"}

// resolveTailscale は、ホストが tailscale の値（-listen は tailscale:<ポート>、-ice-ip は tailscale）を、
// `tailscale ip -4` の最初のアドレスに置き換える。それ以外はそのまま返す。
// Tailscale がまだ起動していなければ失敗し、ユーザーユニットが 10 秒後にやり直す。
func resolveTailscale(v string, withPort bool) (string, error) {
	host, port := v, ""
	if withPort {
		i := strings.LastIndex(v, ":")
		if i < 0 {
			return v, nil
		}
		host, port = v[:i], v[i:]
	}
	if host != "tailscale" {
		return v, nil
	}
	out, err := exec.Command(tailscaleCmd[0], tailscaleCmd[1:]...).Output()
	if err != nil {
		return "", fmt.Errorf("Tailscale の IPv4 アドレスを得られません（tailscaled の起動を待ちます）: %w", err)
	}
	ip, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if ip = strings.TrimSpace(ip); ip == "" {
		return "", fmt.Errorf("Tailscale の IPv4 アドレスがありません")
	}
	return ip + port, nil
}

// tlsFiles は TLS で待ち受けるときの証明書と鍵を返す（平文なら空）。
// TLS にするのは、ループバック以外で待ち受けるとき（証明書は既定の置き場所か指定のもの）と、
// ループバックでも -tls-cert / -tls-key を明示したとき。ループバックの既定（ローカル構成・serve 構成）は平文
func tlsFiles(listen, cert, key string, explicit bool) (string, string) {
	if explicit {
		return cert, key
	}
	if ip, _, err := server.ValidateListen(listen); err == nil && !ip.IsLoopback() {
		return cert, key
	}
	return "", ""
}

// runCheckIdle は、無操作の切断の時間（-idle-timeout・-idle-warn と同じ書き方）を確かめ、実際に使う値を表示する。
// 不正なら 2 を返す（scripts/service-gateway.sh が、環境変数の値を渡す前に使う。2026-12-19）
func runCheckIdle(args []string) int {
	fs := flag.NewFlagSet("check-idle", flag.ContinueOnError)
	timeout := fs.Duration("idle-timeout", server.DefaultIdleTimeout, "無操作で切るまでの時間（0 で切らない）")
	warn := fs.Duration("idle-warn", server.DefaultIdleWarn, "予告の時間")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "使い方: gateway check-idle [-idle-timeout 時間] [-idle-warn 時間]")
		fmt.Fprintln(fs.Output(), "無操作の切断の時間を確かめ、実際に使う値を表示します（ゲートウェイは起動しません）。")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "余分な引数があります: %v\n", fs.Args())
		return 2
	}
	t, w, err := server.EffectiveIdle(*timeout, *warn)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Printf("idle-timeout=%v idle-warn=%v（%s）\n", t, w, server.DescribeIdle(t, w))
	return 0
}

func runEnroll(args []string) int {
	_, defAdmin := defaultPaths()
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	isAdmin := fs.Bool("admin", false, "管理者として登録するトークンを発行する（資格情報の一覧・削除ができる）")
	label := fs.String("label", "", "登録するパスキーのラベル（例: phone、security-key）")
	adminSock := fs.String("admin-socket", defAdmin, "ゲートウェイの管理用ソケット")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "使い方: gateway enroll [--admin] [--label 名前]")
		fmt.Fprintln(fs.Output(), "起動中のゲートウェイに、1 回限り・10 分有効の登録トークンを発行させ、登録用 URL を表示します。")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	r, err := admin.Enroll(*adminSock, *isAdmin, *label)
	if err != nil {
		fmt.Fprintln(os.Stderr, "登録トークンを発行できません:", err)
		return 1
	}
	kind := "一般"
	if r.Admin {
		kind = "管理者"
	}
	fmt.Printf("登録トークンを発行しました（%s、RP ID %s、有効期限 %s まで・1 回限り）\n", kind, r.RPID, r.Expires.Local().Format(time.DateTime))
	if r.Label != "" {
		fmt.Printf("ラベル: %s\n", r.Label)
	}
	fmt.Println("次の URL をパスキーを登録する端末のブラウザで開いてください:")
	for _, u := range r.URLs {
		fmt.Println("  " + u)
	}
	return 0
}

// multiFlag は複数回指定できる文字列フラグ。
type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }

func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}
