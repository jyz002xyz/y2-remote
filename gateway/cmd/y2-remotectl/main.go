// y2-remotectl は、起動中のゲートウェイの設定を読み書きする（docs/SETTINGS.md）。
// ゲートウェイの管理用ソケットを通して話す（設定ファイルを直接は書かない。recover を除く）。
//
// 使い方:
//
//	y2-remotectl status [--json]
//	y2-remotectl config list [--json]
//	y2-remotectl config get <項目> [--json]
//	y2-remotectl config set <項目>=<値> … [--yes] [--json]
//	y2-remotectl config unset <項目> … [--yes] [--json]
//	y2-remotectl config confirm
//	y2-remotectl config revert [--yes]
//	y2-remotectl recover
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/jyz002xyz/y2-remote/gateway/internal/admin"
	"github.com/jyz002xyz/y2-remote/gateway/internal/settings"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// 終了コード
const (
	exitOK       = 0
	exitFail     = 1
	exitUsage    = 2
	exitNoGW     = 3
	exitDeclined = 4
)

const by = "y2-remotectl"

type cli struct {
	sock    string
	json    bool
	yes     bool
	out     io.Writer
	errOut  io.Writer
	in      io.Reader
	isTTY   bool
	wait    time.Duration // 再起動を待つ上限
	poll    time.Duration
	stateFn func() (string, error)
}

func main() {
	defSock, _ := ipc.DefaultAdminSocketPath()
	c := &cli{sock: defSock, out: os.Stdout, errOut: os.Stderr, in: os.Stdin, isTTY: isTerminal(os.Stdin),
		wait: 30 * time.Second, poll: 250 * time.Millisecond, stateFn: settings.StateDir}
	os.Exit(c.run(os.Args[1:]))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `使い方:
  y2-remotectl status [--json]                       ゲートウェイの状態
  y2-remotectl config list [--json]                  設定の一覧
  y2-remotectl config get <項目> [--json]             1 つの項目
  y2-remotectl config set <項目>=<値> … [--yes]       設定を変える（再起動が要る変更は確認する）
  y2-remotectl config unset <項目> … [--yes]          既定に戻す
  y2-remotectl config confirm                        確定待ちの変更を確定する
  y2-remotectl config revert [--yes]                 確定待ちの変更を取り消す
  y2-remotectl recover                               ゲートウェイが止まっているときに、確定待ちの前の設定ファイルに戻す
共通のフラグ:
  --json            JSON で出す
  --yes             確認を省く（端末でないときは、再起動が要る変更に必須）
  --admin-socket P  管理用ソケット（既定 $XDG_RUNTIME_DIR/y2-remote/admin.sock）
終了コード: 0 成功、1 失敗、2 使い方・値の誤り、3 ゲートウェイに接続できない、4 確認で取りやめた
`)
}

// run はフラグと位置引数を分けて処理する（フラグは位置引数の後ろにも書ける）。
func (c *cli) run(args []string) int {
	fs := flag.NewFlagSet("y2-remotectl", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	// 既定は main が決めた c.sock（試験では一時のソケット。ここで既定のパスに戻さない）
	fs.StringVar(&c.sock, "admin-socket", c.sock, "")
	fs.BoolVar(&c.json, "json", c.json, "")
	fs.BoolVar(&c.yes, "yes", c.yes, "")
	help := fs.Bool("help", false, "")
	fs.BoolVar(help, "h", false, "")
	var pos []string
	for len(args) > 0 {
		if err := fs.Parse(args); err != nil {
			fmt.Fprintln(c.errOut, "y2-remotectl:", err)
			usage(c.errOut)
			return exitUsage
		}
		args = fs.Args()
		if len(args) > 0 {
			pos = append(pos, args[0])
			args = args[1:]
		}
	}
	if *help {
		usage(c.out)
		return exitOK
	}
	if len(pos) == 0 {
		usage(c.errOut)
		return exitUsage
	}
	switch pos[0] {
	case "status":
		if len(pos) != 1 {
			break
		}
		return c.status()
	case "recover":
		if len(pos) != 1 {
			break
		}
		return c.recover()
	case "config":
		if len(pos) < 2 {
			break
		}
		rest := pos[2:]
		switch pos[1] {
		case "list":
			if len(rest) == 0 {
				return c.list("")
			}
		case "get":
			if len(rest) == 1 {
				return c.list(rest[0])
			}
		case "set":
			if len(rest) > 0 {
				var ch []admin.Change
				for _, kv := range rest {
					k, v, ok := strings.Cut(kv, "=")
					if !ok || k == "" {
						fmt.Fprintf(c.errOut, "「項目=値」の形で書いてください: %q\n", kv)
						return exitUsage
					}
					ch = append(ch, admin.Change{Key: k, Value: v})
				}
				return c.set(ch)
			}
		case "unset":
			if len(rest) > 0 {
				var ch []admin.Change
				for _, k := range rest {
					ch = append(ch, admin.Change{Key: k, Reset: true})
				}
				return c.set(ch)
			}
		case "confirm":
			if len(rest) == 0 {
				return c.confirm()
			}
		case "revert":
			if len(rest) == 0 {
				return c.revert()
			}
		}
	}
	fmt.Fprintf(c.errOut, "y2-remotectl: 引数が不正です: %s\n", strings.Join(pos, " "))
	usage(c.errOut)
	return exitUsage
}

// call は要求を送る。接続できなければ知らせて exitNoGW を返す。
func (c *cli) call(req admin.Request) (admin.Response, int) {
	req.By = by
	resp, err := admin.Call(c.sock, req)
	if errors.Is(err, admin.ErrUnavailable) {
		fmt.Fprintln(c.errOut, "ゲートウェイが起動していません（管理用ソケットに接続できません）。")
		fmt.Fprintln(c.errOut, "起動するには: systemctl --user start y2-remote-gateway.service")
		return resp, exitNoGW
	}
	if err != nil && resp.Error == "" {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return resp, exitFail
	}
	return resp, exitOK
}

func (c *cli) printJSON(v any) {
	enc := json.NewEncoder(c.out)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func (c *cli) status() int {
	resp, code := c.call(admin.Request{Cmd: "status"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" || resp.Status == nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	if c.json {
		c.printJSON(resp.Status)
		return exitOK
	}
	st := resp.Status
	w := c.out
	fmt.Fprintf(w, "ゲートウェイ: 動作中（PID %d、版 %s、起動 %s）\n", st.PID, st.Version, st.Started.Local().Format("2006-01-02 15:04:05"))
	for _, u := range st.URLs {
		fmt.Fprintf(w, "  URL: %s\n", u)
	}
	fmt.Fprintf(w, "接続中の端末: %d\n", st.Clients)
	fmt.Fprintf(w, "ヘルパー: %s\n", map[bool]string{true: "接続中", false: "未接続"}[st.Helper])
	if st.ConfigFile != "" {
		fmt.Fprintf(w, "設定ファイル: %s\n", st.ConfigFile)
	} else {
		fmt.Fprintln(w, "設定ファイル: 使わない（-config none。設定は変えられません）")
	}
	if st.Trial != nil {
		printTrial(w, st.Trial)
	}
	if st.Last != nil {
		fmt.Fprintf(w, "最後の変更の結果: %s（%s）\n", describeLast(st.Last), st.Last.At.Local().Format("2006-01-02 15:04:05"))
	}
	return exitOK
}

func printTrial(w io.Writer, t *admin.Trial) {
	if t.Phase == settings.PhaseTrial {
		fmt.Fprintf(w, "確定待ち: 残り %d 秒（確定: y2-remotectl config confirm、取り消し: y2-remotectl config revert）\n", (t.RemainingMS+999)/1000)
	} else {
		fmt.Fprintln(w, "確定待ち: 新しい設定で起動しています")
	}
	for _, c := range t.Changes {
		fmt.Fprintf(w, "  %s: %s → %s\n", c.Key, show(c.Old), show(c.New))
	}
}

func describeLast(l *admin.Last) string {
	if l.Result == "confirmed" {
		return "確定（" + l.By + "）"
	}
	reason := map[string]string{
		settings.ReasonRequest: "取り消し", settings.ReasonTimeout: "期限までに確定されず元に戻した",
		settings.ReasonStartFailed: "新しい設定で起動できず元に戻した", settings.ReasonRecover: "recover で元に戻した",
	}[l.Reason]
	if l.Error != "" {
		reason += "：" + l.Error
	}
	return reason
}

func show(v string) string {
	if v == "" {
		return "（空）"
	}
	return v
}

func sourceLabel(s string) string {
	return map[string]string{
		settings.SourceDefault: "既定", settings.SourceSystem: "システムの設定", settings.SourceUser: "利用者の設定",
		settings.SourceFile: "設定ファイル", settings.SourceCommandLine: "コマンドライン",
	}[s]
}

func (c *cli) list(key string) int {
	resp, code := c.call(admin.Request{Cmd: "config_get"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	items := resp.Items
	if key != "" {
		items = nil
		for _, it := range resp.Items {
			if it.Key == key {
				items = []admin.Item{it}
			}
		}
		if items == nil {
			fmt.Fprintf(c.errOut, "知らない項目です: %s\n", key)
			return exitUsage
		}
		if !c.json {
			it := items[0]
			fmt.Fprintln(c.out, it.Value)
			return exitOK
		}
		c.printJSON(items[0])
		return exitOK
	}
	if c.json {
		c.printJSON(items)
		return exitOK
	}
	kind := ""
	for _, it := range items {
		if it.Kind != kind {
			kind = it.Kind
			fmt.Fprintln(c.out, map[string]string{settings.KindServer: "# サーバーの設定", settings.KindClient: "# 端末の既定値"}[kind])
		}
		var notes []string
		notes = append(notes, sourceLabel(it.Source))
		if it.Restart {
			notes = append(notes, "再起動")
		}
		if it.Locked {
			notes = append(notes, "変更不可")
		}
		fmt.Fprintf(c.out, "%-20s = %-32s （%s）\n", it.Key, show(it.Value), strings.Join(notes, "・"))
	}
	return exitOK
}

func (c *cli) printResult(r *admin.Result) {
	for _, e := range r.Errors {
		if e.Key != "" {
			fmt.Fprintf(c.errOut, "  %s: %s\n", e.Key, e.Message)
		} else {
			fmt.Fprintf(c.errOut, "  %s\n", e.Message)
		}
	}
}

// confirmPrompt は、y を答えたときだけ true を返す。
func (c *cli) confirmPrompt(msg string) (bool, int) {
	if c.yes {
		return true, exitOK
	}
	if !c.isTTY {
		fmt.Fprintln(c.errOut, "端末から実行していないので確認できません。--yes を付けてください。")
		return false, exitUsage
	}
	fmt.Fprint(c.errOut, msg+" [y/N] ")
	line, _ := bufio.NewReader(c.in).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes", "はい":
		return true, exitOK
	}
	fmt.Fprintln(c.errOut, "取りやめました。")
	return false, exitDeclined
}

func (c *cli) set(changes []admin.Change) int {
	// まず確かめる（書かない）
	resp, code := c.call(admin.Request{Cmd: "config_validate", Changes: changes})
	if code != exitOK {
		return code
	}
	if resp.Result == nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", resp.Error)
		return exitFail
	}
	r := resp.Result
	if !r.OK {
		if c.json {
			c.printJSON(resp)
		} else {
			fmt.Fprintln(c.errOut, "変更できません:")
			c.printResult(r)
		}
		return exitUsage
	}
	if !c.json {
		for _, ch := range r.Changes {
			fmt.Fprintf(c.out, "%s: %s → %s\n", ch.Key, show(ch.Old), show(ch.New))
		}
		for _, w := range r.Warnings {
			fmt.Fprintln(c.errOut, "注意:", w)
		}
	}
	if r.Restart {
		st, code := c.call(admin.Request{Cmd: "status"})
		if code != exitOK {
			return code
		}
		n, trial := 0, 120
		if st.Status != nil {
			n, trial = st.Status.Clients, st.Status.TrialPeriod
		}
		msg := fmt.Sprintf("この変更にはゲートウェイの再起動が要ります。接続中の端末（%d 台）は切れます。\n"+
			"再起動の後 %d 秒以内に確定（y2-remotectl config confirm、GUI、新しい設定で接続した端末）しないと、元の設定に戻します。続けますか？", n, trial)
		if ok, code := c.confirmPrompt(msg); !ok {
			return code
		}
	}
	old := c.pid()
	resp, code = c.call(admin.Request{Cmd: "config_set", Changes: changes, RestartOK: r.Restart})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		if c.json {
			c.printJSON(resp)
		} else {
			fmt.Fprintln(c.errOut, "変更できません:", resp.Error)
		}
		if resp.Code == "invalid" || resp.Code == "locked" {
			return exitUsage
		}
		return exitFail
	}
	if !resp.Result.Restart {
		if c.json {
			c.printJSON(resp.Result)
		} else {
			fmt.Fprintln(c.out, "変更しました（新しい接続から効きます）。")
		}
		return exitOK
	}
	return c.waitRestart(old)
}

func (c *cli) pid() int {
	resp, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by})
	if err != nil || resp.Status == nil {
		return 0
	}
	return resp.Status.PID
}

// waitRestart は、ゲートウェイが起動し直すのを待ち、新しい設定で動いているか（元に戻したか）を知らせる。
func (c *cli) waitRestart(oldPID int) int {
	if !c.json {
		fmt.Fprintln(c.out, "ゲートウェイを起動し直しています…")
	}
	deadline := time.Now().Add(c.wait)
	time.Sleep(c.poll)
	for time.Now().Before(deadline) {
		resp, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by})
		if err == nil && resp.Status != nil {
			st := resp.Status
			switch {
			case st.Trial != nil && st.Trial.Phase == settings.PhaseTrial:
				if c.json {
					c.printJSON(st)
				} else {
					fmt.Fprintln(c.out, "新しい設定で起動しました。")
					for _, u := range st.URLs {
						fmt.Fprintf(c.out, "  URL: %s\n", u)
					}
					printTrial(c.out, st.Trial)
				}
				return exitOK
			case st.Trial == nil && st.Last != nil && st.Last.Result == "reverted" && time.Since(st.Last.At) < c.wait+5*time.Second:
				if c.json {
					c.printJSON(st)
				} else {
					fmt.Fprintf(c.errOut, "新しい設定では起動できず、元の設定に戻しました（%s）。\n", describeLast(st.Last))
				}
				return exitFail
			}
		}
		time.Sleep(c.poll)
	}
	fmt.Fprintln(c.errOut, "ゲートウェイの再起動を確かめられませんでした。y2-remotectl status と journalctl --user -u y2-remote-gateway で確かめてください。")
	return exitFail
}

func (c *cli) confirm() int {
	resp, code := c.call(admin.Request{Cmd: "config_confirm"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, resp.Error)
		return exitFail
	}
	fmt.Fprintln(c.out, "設定の変更を確定しました。")
	return exitOK
}

func (c *cli) revert() int {
	st, code := c.call(admin.Request{Cmd: "status"})
	if code != exitOK {
		return code
	}
	if st.Status == nil || st.Status.Trial == nil {
		fmt.Fprintln(c.errOut, "確定待ちの変更はありません。")
		return exitFail
	}
	if ok, code := c.confirmPrompt(fmt.Sprintf("元の設定に戻してゲートウェイを起動し直します。接続中の端末（%d 台）は切れます。続けますか？", st.Status.Clients)); !ok {
		return code
	}
	resp, code := c.call(admin.Request{Cmd: "config_revert"})
	if code != exitOK {
		return code
	}
	if resp.Error != "" {
		fmt.Fprintln(c.errOut, resp.Error)
		return exitFail
	}
	fmt.Fprintln(c.out, "元の設定に戻し、ゲートウェイを起動し直します。")
	return exitOK
}

func (c *cli) recover() int {
	if _, err := admin.Call(c.sock, admin.Request{Cmd: "status", By: by}); err == nil {
		fmt.Fprintln(c.errOut, "ゲートウェイが動いています。y2-remotectl config revert を使ってください。")
		return exitFail
	}
	dir, err := c.stateFn()
	if err != nil {
		fmt.Fprintln(c.errOut, "y2-remotectl:", err)
		return exitFail
	}
	p, err := settings.Recover(dir, time.Now())
	if err != nil {
		fmt.Fprintln(c.errOut, "元に戻せません:", err)
		return exitFail
	}
	if p == nil {
		fmt.Fprintln(c.out, "確定待ちの変更はありません。")
		return exitOK
	}
	fmt.Fprintf(c.out, "設定ファイル %s を、変更の前の内容に戻しました。\n", p.File)
	for _, ch := range p.Changes {
		fmt.Fprintf(c.out, "  %s: %s（取り消した値 %s）\n", ch.Key, show(ch.Old), show(ch.New))
	}
	fmt.Fprintln(c.out, "起動するには: systemctl --user start y2-remote-gateway.service")
	return exitOK
}

// isTerminal は f が端末かを返す（/dev/null のような文字デバイスは端末としない。TCGETS が通るかで見る）。
func isTerminal(f *os.File) bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&t)))
	return errno == 0
}
