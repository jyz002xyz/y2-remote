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
	"strings"
	"syscall"
	"time"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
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
	confFiles, err := conffile.Load(flag.CommandLine, "gateway", os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "起動を拒否しました:", err)
		return 2
	}
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "余分な引数があります: %v\n", flag.Args())
		return 2
	}
	if *listen, err = resolveTailscale(*listen, true); err != nil {
		fmt.Fprintln(os.Stderr, "起動できません（-listen）:", err)
		return 1
	}
	if *iceIP, err = resolveTailscale(*iceIP, false); err != nil {
		fmt.Fprintln(os.Stderr, "起動できません（-ice-ip）:", err)
		return 1
	}
	explicit := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	*tlsCert, *tlsKey = tlsFiles(*listen, *tlsCert, *tlsKey, explicit["tls-cert"] || explicit["tls-key"])

	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	log.Info("設定ファイル", "files", confFiles)

	idleT, idleW, err := server.EffectiveIdle(*idleTimeout, *idleWarn)
	if err != nil {
		log.Error("起動を拒否しました", "err", err)
		return 1
	}
	log.Info("無操作の切断", "setting", server.DescribeIdle(idleT, idleW))
	if fi, err := os.Stat(*web); err != nil || !fi.IsDir() {
		log.Error("web ディレクトリが見つかりません（-web で指定）", "path", *web)
		return 1
	}

	s, err := server.New(server.Config{
		Listen: *listen, ICEPort: *icePort, ICEIP: *iceIP, WebDir: *web, Socket: *sock, AdminSocket: *adminSock,
		AllowHosts: allowHosts, RPID: *rpID, RPName: *rpName, TLSCert: *tlsCert, TLSKey: *tlsKey,
		CredDir: *credDir, AuditPath: *auditPath,
		IdleTimeout: idleT, IdleWarn: idleW, HostLayout: *hostLayout,
	}, log)
	if err != nil {
		log.Error("起動を拒否しました", "err", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := s.Run(ctx); err != nil {
		log.Error("終了", "err", err)
		return 1
	}
	return 0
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
