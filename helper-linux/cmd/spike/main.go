// spike はフェーズ2 の事前検証用の試作（cgo なし、godbus を使用）。本番のヘルパーではない。
//
// サブコマンド:
//
//	spike probe
//	    読み取りのみ。ポータルと Mutter の D-Bus インターフェースの有無・バージョン・メソッドと、
//	    Mutter の API を提供しているプロセスが属する logind のセッションを表示する。
//	spike portal -dir DIR [-seconds 5] [-encoder auto|x264|va|ffmpeg]
//	    方式 A：RemoteDesktop + ScreenCast ポータルでセッションを作り、画面を H.264 で DIR に保存する。
//	    persist_mode=2 で restore_token を受け取り、DIR/restore_token（0600）に保存する。
//	    2 回目以降はそのトークンを使い、承認なしで開始できるかを確かめる。
//	spike mutter -dir DIR [-seconds 5] [-encoder ...] [-virtual WxH]
//	    方式 B：org.gnome.Mutter.RemoteDesktop / ScreenCast を直接使い、同じことを行う。
//	spike testwin -dir DIR / testwin-focus -dir DIR / testwin-log -dir DIR
//	    入力の試験用のウィンドウ（Chrome のキオスクモード）を開く／フォーカスを確かめる／記録を表示する。
//	spike termwin -dir DIR / termwin-focus -dir DIR / termwin-log -dir DIR
//	    端末の試験用のウィンドウ（Ptyxis の別インスタンスで、シェルなしに termview を直接実行）を開く／確かめる／記録を表示する。
//	spike inject -socket PATH -dir DIR [-mode chrome|term]
//	    試験用のウィンドウにフォーカスがあることを確かめながら、helper-linux へ決まった入力を IPC で送る。
//	spike clipread
//	    クリップボードのテキストの SHA-256 と長さを表示する（内容は表示しない）。
//	spike ipc -socket PATH -dir DIR [-seconds 10]
//	    ゲートウェイの代わりに helper-linux へ IPC で接続し、映像だけを受け取って測る（入力は送らない）。
//	    video_info、フレーム数、IDR の間隔、キーフレーム要求から IDR までの時間を表示し、DIR/ipc.h264 を ffprobe で確かめる。
//
// どの方式でも入力の注入は行わない（メソッドの存在の確認まで）。
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "使い方: spike probe | portal -dir DIR | mutter -dir DIR")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "probe":
		err = probe()
	case "testwin":
		fs := flag.NewFlagSet("testwin", flag.ExitOnError)
		dir := fs.String("dir", "", "作業用のディレクトリ（必須）")
		chrome := fs.String("chrome", "google-chrome", "Chrome の実行ファイル")
		ime := fs.Bool("wayland-ime", false, "Chrome に --enable-wayland-ime を付ける（Wayland の text-input-v3 で IME を使う）")
		_ = fs.Parse(os.Args[2:])
		err = testwinOpen(*dir, *chrome, *ime)
	case "testwin-log":
		fs := flag.NewFlagSet("testwin-log", flag.ExitOnError)
		dir := fs.String("dir", "", "testwin の作業用のディレクトリ（必須）")
		_ = fs.Parse(os.Args[2:])
		err = testwinLog(*dir)
	case "testwin-focus":
		fs := flag.NewFlagSet("testwin-focus", flag.ExitOnError)
		dir := fs.String("dir", "", "testwin の作業用のディレクトリ（必須）")
		_ = fs.Parse(os.Args[2:])
		var ok bool
		ok, err = focused(*dir)
		fmt.Println("フォーカス:", ok)
		if err == nil && !ok {
			os.Exit(1)
		}
	case "inject":
		fs := flag.NewFlagSet("inject", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux の IPC ソケット（必須）")
		dir := fs.String("dir", "", "試験用のウィンドウの作業用のディレクトリ（必須。フォーカスの確認に使う）")
		mode := fs.String("mode", "chrome", "chrome（testwin）/ term（termwin）")
		_ = fs.Parse(os.Args[2:])
		err = runInjectTest(*sock, *dir, *mode)
	case "virtualtest":
		fs := flag.NewFlagSet("virtualtest", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux の IPC ソケット（必須）")
		win := fs.String("win-dir", "", "Chrome の試験用のウィンドウの作業用のディレクトリ（必須）")
		flags := fs.String("flag-dir", "", "スクリプトとの待ち合わせに使うディレクトリ（必須）")
		w := fs.Int("width", 1280, "仮想モニタの幅（helper-linux の -virtual-size と同じ）")
		h := fs.Int("height", 720, "仮想モニタの高さ")
		_ = fs.Parse(os.Args[2:])
		err = runVirtualTest(*sock, *win, *flags, *w, *h)
	case "monitors":
		var s string
		if s, err = monitors(); err == nil {
			fmt.Println(s)
		}
	case "keeptest":
		fs := flag.NewFlagSet("keeptest", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux の IPC ソケット（必須）")
		term := fs.String("term-dir", "", "端末の試験用のウィンドウの作業用のディレクトリ（必須）")
		win := fs.String("win-dir", "", "Chrome の試験用のウィンドウの作業用のディレクトリ（必須）")
		flags := fs.String("flag-dir", "", "スクリプトとの待ち合わせに使うディレクトリ（必須）")
		clip := fs.String("clip-text", "クリップボード方式", "クリップボード方式で送る確定文字列")
		_ = fs.Parse(os.Args[2:])
		err = runKeepTest(*sock, *term, *win, *flags, *clip)
	case "termwin", "termview", "termwin-log", "termwin-focus":
		fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
		dir := fs.String("dir", "", "作業用のディレクトリ（必須）")
		_ = fs.Parse(os.Args[2:])
		switch os.Args[1] {
		case "termwin":
			err = termwinOpen(*dir)
		case "termview":
			err = termviewRun(*dir)
		case "termwin-log":
			err = termwinLog(*dir)
		default:
			var ok bool
			ok, err = termFocused(*dir)
			fmt.Println("フォーカス:", ok)
			if err == nil && !ok {
				os.Exit(1)
			}
		}
	case "ibustest":
		fs := flag.NewFlagSet("ibustest", flag.ExitOnError)
		addr := fs.String("address", "", "隔離した ibus-daemon のアドレス（必須。実際のデスクトップのものは使わない）")
		dir := fs.String("dir", "", "記録ファイルを置くディレクトリ（必須）")
		hold := fs.Duration("hold", 0, "復元してから切断するまでの時間")
		initEngine := fs.String("engine", "anthy", "試験の前に設定しておくエンジン")
		_ = fs.Parse(os.Args[2:])
		err = ibusTest(*addr, *dir, *initEngine, *hold)
	case "clipread":
		err = clipRead()
	case "ipc":
		fs := flag.NewFlagSet("ipc", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux の IPC ソケット（必須）")
		dir := fs.String("dir", "", "出力先のディレクトリ（必須）")
		secs := fs.Int("seconds", 10, "受け取る秒数")
		_ = fs.Parse(os.Args[2:])
		if *sock == "" || *dir == "" {
			fmt.Fprintln(os.Stderr, "-socket と -dir を指定してください")
			os.Exit(2)
		}
		err = runIPC(*sock, *dir, *secs)
	case "portal", "mutter":
		fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
		dir := fs.String("dir", "", "出力先のディレクトリ（必須。一時ディレクトリを指定する）")
		secs := fs.Int("seconds", 5, "録画する秒数")
		enc := fs.String("encoder", "auto", "auto | x264（gst x264enc）| va（gst vah264enc）| ffmpeg（gst で生の映像を取り、ffmpeg の libx264 で符号化）")
		virt := fs.String("virtual", "", "mutter のみ：実モニタの代わりに仮想モニタ（例 1280x720）を録画する")
		_ = fs.Parse(os.Args[2:])
		if *dir == "" {
			fmt.Fprintln(os.Stderr, "-dir を指定してください")
			os.Exit(2)
		}
		if os.Args[1] == "portal" {
			err = runPortal(*dir, *secs, *enc)
		} else {
			err = runMutter(*dir, *secs, *enc, *virt)
		}
	default:
		err = fmt.Errorf("不明なサブコマンド: %s", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "失敗:", err)
		os.Exit(1)
	}
}

// ---- probe ----

func probe() error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("セッションバスに接続できません: %w", err)
	}
	defer conn.Close()
	sys, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("システムバスに接続できません: %w", err)
	}
	defer sys.Close()

	fmt.Println("セッションバス:", os.Getenv("DBUS_SESSION_BUS_ADDRESS"), " 自分の名前:", conn.Names()[0])
	fmt.Println("自分のプロセス:", selfSession())

	type target struct {
		bus, path string
		ifaces    []string
		props     []string
	}
	targets := []target{
		{"org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop",
			[]string{"org.freedesktop.portal.ScreenCast", "org.freedesktop.portal.RemoteDesktop"},
			[]string{"version", "AvailableSourceTypes", "AvailableCursorModes", "AvailableDeviceTypes"}},
		{"org.gnome.Mutter.ScreenCast", "/org/gnome/Mutter/ScreenCast",
			[]string{"org.gnome.Mutter.ScreenCast"}, []string{"Version"}},
		{"org.gnome.Mutter.RemoteDesktop", "/org/gnome/Mutter/RemoteDesktop",
			[]string{"org.gnome.Mutter.RemoteDesktop"}, []string{"Version", "SupportedDeviceTypes"}},
	}
	for _, t := range targets {
		fmt.Printf("\n== %s %s\n", t.bus, t.path)
		var owner string
		if err := conn.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, t.bus).Store(&owner); err != nil {
			// D-Bus 起動させない（グラフィカルセッションがないと、ポータルは起動待ちのまま止まるため）
			fmt.Println("  所有者なし（未起動）。D-Bus 起動はさせずに次へ:", err)
			continue
		} else {
			var pid uint32
			_ = conn.BusObject().Call("org.freedesktop.DBus.GetConnectionUnixProcessID", 0, owner).Store(&pid)
			fmt.Printf("  所有者 %s pid=%d exe=%s\n", owner, pid, exe(pid))
			if pid != 0 {
				var sess dbus.ObjectPath
				err := sys.Object("org.freedesktop.login1", "/org/freedesktop/login1").
					Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, pid).Store(&sess)
				if err != nil {
					fmt.Println("  logind のセッション: なし（", err, "）")
				} else {
					so := sys.Object("org.freedesktop.login1", sess)
					var out []string
					for _, p := range []string{"Id", "Type", "Class", "Remote", "Service", "Seat", "State"} {
						v, err := so.GetProperty("org.freedesktop.login1.Session." + p)
						if err == nil {
							out = append(out, fmt.Sprintf("%s=%v", p, v.Value()))
						}
					}
					fmt.Println("  logind のセッション:", strings.Join(out, " "))
				}
			}
		}
		obj := conn.Object(t.bus, dbus.ObjectPath(t.path))
		node, err := introspect.Call(obj)
		if err != nil {
			fmt.Println("  introspect 失敗:", err)
			continue
		}
		for _, want := range t.ifaces {
			found := false
			for _, in := range node.Interfaces {
				if in.Name != want {
					continue
				}
				found = true
				var ms []string
				for _, m := range in.Methods {
					ms = append(ms, m.Name)
				}
				sort.Strings(ms)
				fmt.Printf("  %s\n    メソッド: %s\n", want, strings.Join(ms, ", "))
				for _, p := range t.props {
					v, err := obj.GetProperty(want + "." + p)
					if err == nil {
						fmt.Printf("    %s = %v\n", p, v.Value())
					}
				}
			}
			if !found {
				fmt.Printf("  %s: なし\n", want)
			}
		}
	}
	return nil
}

func exe(pid uint32) string {
	if pid == 0 {
		return "?"
	}
	p, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil {
		return "?（" + err.Error() + "）"
	}
	return p
}

// ---- 方式 A：ポータル ----

const (
	portalBus  = "org.freedesktop.portal.Desktop"
	portalPath = "/org/freedesktop/portal/desktop"
	ifRD       = "org.freedesktop.portal.RemoteDesktop"
	ifSC       = "org.freedesktop.portal.ScreenCast"
)

type portal struct {
	conn    *dbus.Conn
	obj     dbus.BusObject
	sender  string
	signals chan *dbus.Signal
	n       int
}

// request はポータルのメソッドを呼び、Request の Response シグナルを待つ。
// 戻り値は response コード（0 成功、1 利用者が取り消し、2 その他）と results。
func (p *portal) request(method string, timeout time.Duration, args ...any) (uint32, map[string]dbus.Variant, time.Duration, error) {
	p.n++
	token := fmt.Sprintf("y2spike%d_%d", os.Getpid(), p.n)
	reqPath := dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/portal/desktop/request/%s/%s", p.sender, token))
	if err := p.conn.AddMatchSignal(dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface("org.freedesktop.portal.Request"), dbus.WithMatchMember("Response")); err != nil {
		return 0, nil, 0, err
	}
	defer p.conn.RemoveMatchSignal(dbus.WithMatchObjectPath(reqPath),
		dbus.WithMatchInterface("org.freedesktop.portal.Request"), dbus.WithMatchMember("Response"))
	// options は最後の引数（a{sv}）。handle_token を足す
	opts := args[len(args)-1].(map[string]dbus.Variant)
	opts["handle_token"] = dbus.MakeVariant(token)
	start := time.Now()
	var got dbus.ObjectPath
	if err := p.obj.Call(method, 0, args...).Store(&got); err != nil {
		return 0, nil, 0, fmt.Errorf("%s: %w", method, err)
	}
	if got != reqPath {
		return 0, nil, 0, fmt.Errorf("%s: 想定外の Request のパス %s（想定 %s）", method, got, reqPath)
	}
	deadline := time.After(timeout)
	for {
		select {
		case s := <-p.signals:
			if s.Path != reqPath || s.Name != "org.freedesktop.portal.Request.Response" || len(s.Body) != 2 {
				continue
			}
			code, _ := s.Body[0].(uint32)
			res, _ := s.Body[1].(map[string]dbus.Variant)
			return code, res, time.Since(start), nil
		case <-deadline:
			return 0, nil, time.Since(start), fmt.Errorf("%s: %v 以内に応答がありません", method, timeout)
		}
	}
}

func runPortal(dir string, secs int, enc string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	sender := strings.ReplaceAll(strings.TrimPrefix(conn.Names()[0], ":"), ".", "_")
	sig := make(chan *dbus.Signal, 32)
	conn.Signal(sig)
	p := &portal{conn: conn, obj: conn.Object(portalBus, portalPath), sender: sender, signals: sig}

	for _, in := range []string{ifSC, ifRD} {
		v, err := p.obj.GetProperty(in + ".version")
		if err != nil {
			return fmt.Errorf("%s の version を取得できません: %w", in, err)
		}
		fmt.Printf("%s version=%v\n", in, v.Value())
	}

	tokenFile := filepath.Join(dir, "restore_token")
	restore := ""
	if b, err := os.ReadFile(tokenFile); err == nil {
		restore = strings.TrimSpace(string(b))
		fmt.Printf("保存済みの restore_token を使います（%d 文字）\n", len(restore))
	} else {
		fmt.Println("restore_token なし（初回）。承認ダイアログが出るはずです")
	}

	// 1. CreateSession
	code, res, _, err := p.request(ifRD+".CreateSession", 10*time.Second, map[string]dbus.Variant{
		"session_handle_token": dbus.MakeVariant(fmt.Sprintf("y2spikes%d", os.Getpid())),
	})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("CreateSession: response=%d", code)
	}
	sh, _ := res["session_handle"].Value().(string)
	session := dbus.ObjectPath(sh)
	fmt.Println("セッション:", session)
	defer func() {
		_ = conn.Object(portalBus, session).Call("org.freedesktop.portal.Session.Close", 0).Err
		fmt.Println("セッションを閉じました")
	}()

	// 2. SelectDevices（キーボード 1 + ポインタ 2。persist_mode=2 で、明示的に取り消すまで有効）
	devOpts := map[string]dbus.Variant{
		"types":        dbus.MakeVariant(uint32(3)),
		"persist_mode": dbus.MakeVariant(uint32(2)),
	}
	if restore != "" {
		devOpts["restore_token"] = dbus.MakeVariant(restore)
	}
	if code, _, _, err = p.request(ifRD+".SelectDevices", 10*time.Second, session, devOpts); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("SelectDevices: response=%d", code)
	}

	// 3. SelectSources（モニタ 1 台、カーソルは映像に埋め込む）
	if code, _, _, err = p.request(ifSC+".SelectSources", 10*time.Second, session, map[string]dbus.Variant{
		"types":       dbus.MakeVariant(uint32(1)),
		"multiple":    dbus.MakeVariant(false),
		"cursor_mode": dbus.MakeVariant(uint32(2)),
	}); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("SelectSources: response=%d", code)
	}

	// 4. Start（ここで承認ダイアログが出る。restore_token が有効なら出ない）
	fmt.Println("Start を呼びます（初回はデスクトップで承認してください。最大 120 秒待ちます）")
	code, res, took, err := p.request(ifRD+".Start", 120*time.Second, session, "", map[string]dbus.Variant{})
	if err != nil {
		return err
	}
	fmt.Printf("Start: response=%d（%.2f 秒）\n", code, took.Seconds())
	if code != 0 {
		return fmt.Errorf("Start が承認されませんでした（response=%d。1 は取り消し）", code)
	}
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Println("results のキー:", strings.Join(keys, ", "))
	if v, ok := res["devices"]; ok {
		fmt.Println("devices =", v.Value())
	}
	if v, ok := res["persist_mode"]; ok {
		fmt.Println("persist_mode（実際の値）=", v.Value())
	}
	if v, ok := res["restore_token"]; ok {
		tok, _ := v.Value().(string)
		if err := os.WriteFile(tokenFile, []byte(tok+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Printf("新しい restore_token を %s（0600）に保存しました（%d 文字。前回と同じ=%v）\n", tokenFile, len(tok), tok == restore)
	} else {
		fmt.Println("restore_token は返りませんでした")
	}
	node, w, h, err := firstStream(res["streams"])
	if err != nil {
		return err
	}
	fmt.Printf("PipeWire ノード %d（%dx%d）\n", node, w, h)

	// 5. 入力の注入メソッドの存在確認（呼ばない）
	if node, err := introspect.Call(p.obj); err == nil {
		for _, in := range node.Interfaces {
			if in.Name == ifRD {
				var ms []string
				for _, m := range in.Methods {
					if strings.HasPrefix(m.Name, "Notify") {
						ms = append(ms, m.Name)
					}
				}
				sort.Strings(ms)
				fmt.Println("入力の注入メソッド（呼ばない）:", strings.Join(ms, ", "))
			}
		}
	}

	// 6. OpenPipeWireRemote で PipeWire への接続（fd）を受け取り、GStreamer に渡す
	var fd dbus.UnixFD
	if err := p.obj.Call(ifSC+".OpenPipeWireRemote", 0, session, map[string]dbus.Variant{}).Store(&fd); err != nil {
		return fmt.Errorf("OpenPipeWireRemote: %w", err)
	}
	f := os.NewFile(uintptr(fd), "pipewire-remote")
	defer f.Close()
	return record(dir, "portal", secs, enc, node, w, h, f)
}

// firstStream は Start の results の streams（a(ua{sv})）から最初のノードと大きさを取り出す。
func firstStream(v dbus.Variant) (uint32, int32, int32, error) {
	list, ok := v.Value().([][]any)
	if !ok || len(list) == 0 || len(list[0]) != 2 {
		return 0, 0, 0, fmt.Errorf("streams の形式が想定外: %T %v", v.Value(), v.Value())
	}
	node, _ := list[0][0].(uint32)
	props, _ := list[0][1].(map[string]dbus.Variant)
	var w, h int32
	if sz, ok := props["size"]; ok {
		if s, ok := sz.Value().([]any); ok && len(s) == 2 {
			w, _ = s[0].(int32)
			h, _ = s[1].(int32)
		}
	}
	return node, w, h, nil
}

// ---- 方式 B：Mutter の API を直接使う ----

func runMutter(dir string, secs int, enc, virtual string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	sig := make(chan *dbus.Signal, 32)
	conn.Signal(sig)

	fmt.Println("自分のプロセス:", selfSession())
	rd := conn.Object("org.gnome.Mutter.RemoteDesktop", "/org/gnome/Mutter/RemoteDesktop")
	sc := conn.Object("org.gnome.Mutter.ScreenCast", "/org/gnome/Mutter/ScreenCast")
	for _, x := range []struct {
		o    dbus.BusObject
		prop string
	}{{rd, "org.gnome.Mutter.RemoteDesktop.Version"}, {rd, "org.gnome.Mutter.RemoteDesktop.SupportedDeviceTypes"}, {sc, "org.gnome.Mutter.ScreenCast.Version"}} {
		v, err := x.o.GetProperty(x.prop)
		if err != nil {
			return fmt.Errorf("%s を取得できません: %w", x.prop, err)
		}
		fmt.Printf("%s = %v\n", x.prop, v.Value())
	}

	// 1. RemoteDesktop のセッション
	var rdPath dbus.ObjectPath
	if err := rd.Call("org.gnome.Mutter.RemoteDesktop.CreateSession", 0).Store(&rdPath); err != nil {
		return fmt.Errorf("RemoteDesktop.CreateSession: %w", err)
	}
	fmt.Println("RemoteDesktop のセッション:", rdPath)
	rds := conn.Object("org.gnome.Mutter.RemoteDesktop", rdPath)
	started := false
	defer func() {
		if started {
			err := rds.Call("org.gnome.Mutter.RemoteDesktop.Session.Stop", 0).Err
			fmt.Println("RemoteDesktop のセッションを止めました", errString(err))
		}
	}()
	idv, err := rds.GetProperty("org.gnome.Mutter.RemoteDesktop.Session.SessionId")
	if err != nil {
		return fmt.Errorf("SessionId: %w", err)
	}
	sid, _ := idv.Value().(string)

	// 2. ScreenCast のセッション（RemoteDesktop のセッションに結び付ける）
	var scPath dbus.ObjectPath
	if err := sc.Call("org.gnome.Mutter.ScreenCast.CreateSession", 0, map[string]dbus.Variant{
		"remote-desktop-session-id": dbus.MakeVariant(sid),
	}).Store(&scPath); err != nil {
		return fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	fmt.Println("ScreenCast のセッション:", scPath)
	scs := conn.Object("org.gnome.Mutter.ScreenCast", scPath)

	// 3. 録画対象（実モニタまたは仮想モニタ）
	var stPath dbus.ObjectPath
	props := map[string]dbus.Variant{"cursor-mode": dbus.MakeVariant(uint32(1))} // 1 = 映像に埋め込む
	if virtual != "" {
		err = scs.Call("org.gnome.Mutter.ScreenCast.Session.RecordVirtual", 0, props).Store(&stPath)
	} else {
		conn2 := connector(conn)
		fmt.Printf("RecordMonitor の connector=%q\n", conn2)
		err = scs.Call("org.gnome.Mutter.ScreenCast.Session.RecordMonitor", 0, conn2, props).Store(&stPath)
	}
	if err != nil {
		return fmt.Errorf("Record: %w", err)
	}
	fmt.Println("ストリーム:", stPath)
	if err := conn.AddMatchSignal(dbus.WithMatchObjectPath(stPath),
		dbus.WithMatchInterface("org.gnome.Mutter.ScreenCast.Stream")); err != nil {
		return err
	}

	// 4. 入力の注入メソッドの存在確認（呼ばない）
	if n, err := introspect.Call(rds); err == nil {
		for _, in := range n.Interfaces {
			if in.Name == "org.gnome.Mutter.RemoteDesktop.Session" {
				var ms []string
				for _, m := range in.Methods {
					ms = append(ms, m.Name)
				}
				sort.Strings(ms)
				fmt.Println("RemoteDesktop.Session のメソッド（Notify* は呼ばない）:", strings.Join(ms, ", "))
			}
		}
	}

	// 5. 開始（承認ダイアログが出るかどうかを利用者に確かめてもらう）
	t0 := time.Now()
	if err := rds.Call("org.gnome.Mutter.RemoteDesktop.Session.Start", 0).Err; err != nil {
		return fmt.Errorf("RemoteDesktop.Session.Start: %w", err)
	}
	started = true
	var node uint32
	deadline := time.After(10 * time.Second)
wait:
	for {
		select {
		case s := <-sig:
			if s.Path == stPath && s.Name == "org.gnome.Mutter.ScreenCast.Stream.PipeWireStreamAdded" && len(s.Body) == 1 {
				node, _ = s.Body[0].(uint32)
				break wait
			}
		case <-deadline:
			return errors.New("PipeWireStreamAdded が 10 秒以内に届きません")
		}
	}
	fmt.Printf("Start から %.2f 秒で PipeWire ノード %d\n", time.Since(t0).Seconds(), node)
	var w, h int32
	if v, err := conn.Object("org.gnome.Mutter.ScreenCast", stPath).GetProperty("org.gnome.Mutter.ScreenCast.Stream.Parameters"); err == nil {
		if m, ok := v.Value().(map[string]dbus.Variant); ok {
			fmt.Println("Stream.Parameters =", m)
			if sz, ok := m["size"]; ok {
				if s, ok := sz.Value().([]any); ok && len(s) == 2 {
					w, _ = s[0].(int32)
					h, _ = s[1].(int32)
				}
			}
		}
	}
	// Mutter の API では fd を受け取らない。既定の PipeWire（このユーザーの pipewire-0）に接続する
	return record(dir, "mutter", secs, enc, node, w, h, nil)
}

// connector は DisplayConfig.GetCurrentState から最初のモニタの connector 名を返す。取れなければ空文字。
func connector(conn *dbus.Conn) string {
	o := conn.Object("org.gnome.Mutter.DisplayConfig", "/org/gnome/Mutter/DisplayConfig")
	c := o.Call("org.gnome.Mutter.DisplayConfig.GetCurrentState", 0)
	if c.Err != nil || len(c.Body) < 2 {
		return ""
	}
	mons, ok := c.Body[1].([][]any)
	if !ok || len(mons) == 0 {
		return ""
	}
	spec, ok := mons[0][0].([]any)
	if !ok || len(spec) == 0 {
		return ""
	}
	s, _ := spec[0].(string)
	return s
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return "（" + err.Error() + "）"
}

// ---- 録画（GStreamer の子プロセス） ----

func has(elem string) bool {
	return exec.Command("gst-inspect-1.0", "--exists", elem).Run() == nil
}

// record は PipeWire のノードを secs 秒だけ H.264（Annex-B）で dir に保存し、ffprobe で確かめる。
// pw が nil でなければ、それを PipeWire への接続（ポータルの fd）として子プロセスの fd 3 に渡す。
func record(dir, name string, secs int, enc string, node uint32, w, h int32, pw *os.File) error {
	if enc == "auto" {
		switch {
		case has("vah264enc") || has("vah264lpenc"):
			enc = "va"
		case has("x264enc"):
			enc = "x264"
		default:
			enc = "ffmpeg"
		}
	}
	out := filepath.Join(dir, fmt.Sprintf("%s-%s.h264", name, enc))
	src := fmt.Sprintf("pipewiresrc path=%d do-timestamp=true keepalive-time=100", node)
	if pw != nil {
		src = fmt.Sprintf("pipewiresrc fd=3 path=%d do-timestamp=true keepalive-time=100", node)
	}
	// 大きさは偶数にそろえ、30 fps に固定する（画面に変化がないとフレームが来ないため keepalive で補う）
	raw := "videoconvert ! videoscale ! videorate ! video/x-raw,format=I420,framerate=30/1"
	if w > 0 && h > 0 {
		raw += fmt.Sprintf(",width=%d,height=%d", w&^1, h&^1)
	}
	var cmd *exec.Cmd
	var ff *exec.Cmd
	switch enc {
	case "x264":
		p := fmt.Sprintf("%s ! %s ! x264enc tune=zerolatency speed-preset=ultrafast key-int-max=60 bitrate=6000 ! "+
			"video/x-h264,profile=constrained-baseline,stream-format=byte-stream ! filesink location=%s", src, raw, out)
		cmd = exec.Command("gst-launch-1.0", append([]string{"-e", "-q"}, strings.Fields(p)...)...)
	case "va":
		// Ice Lake（iHD）の H.264 は低電力版（EncSliceLP）だけなので、vah264enc がなければ vah264lpenc を使う
		elem := "vah264enc"
		if !has(elem) {
			elem = "vah264lpenc"
		}
		p := fmt.Sprintf("%s ! %s ! %s key-int-max=60 bitrate=6000 ! "+
			"video/x-h264,profile=constrained-baseline,stream-format=byte-stream ! filesink location=%s", src, strings.Replace(raw, "I420", "NV12", 1), elem, out)
		cmd = exec.Command("gst-launch-1.0", append([]string{"-e", "-q"}, strings.Fields(p)...)...)
	case "ffmpeg":
		if w <= 0 || h <= 0 {
			return errors.New("ffmpeg の経路では映像の大きさが必要です（ストリームの size が取れませんでした）")
		}
		p := fmt.Sprintf("%s ! %s ! fdsink fd=1", src, raw)
		cmd = exec.Command("gst-launch-1.0", append([]string{"-e", "-q"}, strings.Fields(p)...)...)
		ff = exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
			"-f", "rawvideo", "-pix_fmt", "yuv420p", "-s", fmt.Sprintf("%dx%d", w&^1, h&^1), "-r", "30", "-i", "-",
			"-c:v", "libx264", "-profile:v", "baseline", "-tune", "zerolatency", "-preset", "ultrafast", "-g", "60",
			"-f", "h264", out)
		r, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		ff.Stdin = r
		ff.Stderr = os.Stderr
	default:
		return fmt.Errorf("不明なエンコーダ: %s", enc)
	}
	if pw != nil {
		cmd.ExtraFiles = []*os.File{pw}
	}
	cmd.Stderr = os.Stderr
	fmt.Println("録画:", strings.Join(cmd.Args, " "))
	shell := shellPID()
	shell0 := cpuTicks(shell)
	t0 := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	if ff != nil {
		if err := ff.Start(); err != nil {
			_ = cmd.Process.Kill()
			return err
		}
	}
	intr := make(chan os.Signal, 1)
	signal.Notify(intr, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(intr)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-time.After(time.Duration(secs) * time.Second):
	case <-intr:
	case err := <-done:
		return fmt.Errorf("GStreamer が途中で終了しました: %v", err)
	}
	_ = cmd.Process.Signal(os.Interrupt) // -e により EOS を流してから終わる
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if ff != nil {
		_ = ff.Wait()
	}
	wall := time.Since(t0).Seconds()
	cpu := func(c *exec.Cmd) float64 {
		if c == nil || c.ProcessState == nil {
			return 0
		}
		return (c.ProcessState.UserTime() + c.ProcessState.SystemTime()).Seconds()
	}
	fmt.Printf("CPU 負荷（%.1f 秒の間、1 コア = 100%%）: gst-launch %.0f%%", wall, 100*cpu(cmd)/wall)
	if ff != nil {
		fmt.Printf("、ffmpeg %.0f%%", 100*cpu(ff)/wall)
	}
	if shell > 0 {
		fmt.Printf("、gnome-shell（pid %d）%.0f%%", shell, 100*float64(cpuTicks(shell)-shell0)/100/wall)
	}
	fmt.Println()
	pr, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,profile,width,height,nb_read_frames", "-of", "default=nw=1", out).CombinedOutput()
	st, _ := os.Stat(out)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	fmt.Printf("出力 %s（%d バイト）\n%s", out, size, pr)
	if err != nil || size == 0 {
		return fmt.Errorf("出力を確認できません: %v", err)
	}
	return nil
}

// shellPID は org.gnome.Mutter.ScreenCast を提供しているプロセス（gnome-shell）の pid を返す。取れなければ 0。
func shellPID() uint32 {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return 0
	}
	defer conn.Close()
	var owner string
	if conn.BusObject().Call("org.freedesktop.DBus.GetNameOwner", 0, "org.gnome.Mutter.ScreenCast").Store(&owner) != nil {
		return 0
	}
	var pid uint32
	_ = conn.BusObject().Call("org.freedesktop.DBus.GetConnectionUnixProcessID", 0, owner).Store(&pid)
	return pid
}

// cpuTicks は /proc/<pid>/stat の utime + stime（クロックティック、通常 100 Hz）を返す。
func cpuTicks(pid uint32) int64 {
	if pid == 0 {
		return 0
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// comm に空白が入りうるので、最後の ')' の後から数える（state が 3 番目の項目）
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 13 {
		return 0
	}
	u, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return u + st
}

// selfSession は自分のプロセスの pid と、属する logind のセッションの要約を返す。
func selfSession() string {
	pid := uint32(os.Getpid())
	sys, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Sprintf("pid=%d（システムバスに接続できません）", pid)
	}
	defer sys.Close()
	var sess dbus.ObjectPath
	if err := sys.Object("org.freedesktop.login1", "/org/freedesktop/login1").
		Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, pid).Store(&sess); err != nil {
		return fmt.Sprintf("pid=%d logind のセッションなし（%v）", pid, err)
	}
	so := sys.Object("org.freedesktop.login1", sess)
	out := []string{fmt.Sprintf("pid=%d", pid)}
	for _, p := range []string{"Id", "Type", "Class", "Remote", "Service"} {
		if v, err := so.GetProperty("org.freedesktop.login1.Session." + p); err == nil {
			out = append(out, fmt.Sprintf("%s=%v", p, v.Value()))
		}
	}
	return strings.Join(out, " ")
}
