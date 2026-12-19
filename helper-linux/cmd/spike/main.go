// spike is a prototype for the phase 2 pre-validation (no cgo, uses godbus). It is not the production helper.
//
// Subcommands:
//
//	spike probe
//	    Read-only. Shows whether the portal and Mutter D-Bus interfaces exist, their versions and methods, and
//	    the logind session of the process that provides the Mutter API.
//	spike portal -dir DIR [-seconds 5] [-encoder auto|x264|va|ffmpeg]
//	    Method A: creates a session with the RemoteDesktop + ScreenCast portals and saves the screen as H.264 in DIR.
//	    Receives a restore_token with persist_mode=2 and saves it to DIR/restore_token (0600).
//	    From the second run on, uses that token to check whether it can start without approval.
//	spike mutter -dir DIR [-seconds 5] [-encoder ...] [-virtual WxH]
//	    Method B: does the same using org.gnome.Mutter.RemoteDesktop / ScreenCast directly.
//	spike testwin -dir DIR / testwin-focus -dir DIR / testwin-log -dir DIR
//	    Opens the input test window (Chrome kiosk mode) / checks its focus / shows its record.
//	spike termwin -dir DIR / termwin-focus -dir DIR / termwin-log -dir DIR
//	    Opens the terminal test window (a separate Ptyxis instance running termview directly, without a shell) /
//	    checks it / shows its record.
//	spike inject -socket PATH -dir DIR [-mode chrome|term]
//	    Sends a fixed sequence of input to helper-linux over IPC while checking that the test window has focus.
//	spike clipread
//	    Shows the SHA-256 and length of the clipboard text (never the content).
//	spike ipc -socket PATH -dir DIR [-seconds 10]
//	    Connects to helper-linux over IPC in place of the gateway and only receives and measures video (sends no
//	    input). Shows video_info, the frame count, IDR intervals and the time from a keyframe request to the IDR,
//	    and checks DIR/ipc.h264 with ffprobe.
//
// None of the methods inject input (they only check that the methods exist).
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
		fmt.Fprintln(os.Stderr, "usage: spike probe | portal -dir DIR | mutter -dir DIR")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "probe":
		err = probe()
	case "testwin":
		fs := flag.NewFlagSet("testwin", flag.ExitOnError)
		dir := fs.String("dir", "", "working directory (required)")
		chrome := fs.String("chrome", "google-chrome", "Chrome executable")
		ime := fs.Bool("wayland-ime", false, "pass --enable-wayland-ime to Chrome (use the IME through Wayland text-input-v3)")
		_ = fs.Parse(os.Args[2:])
		err = testwinOpen(*dir, *chrome, *ime)
	case "testwin-log":
		fs := flag.NewFlagSet("testwin-log", flag.ExitOnError)
		dir := fs.String("dir", "", "testwin working directory (required)")
		_ = fs.Parse(os.Args[2:])
		err = testwinLog(*dir)
	case "testwin-focus":
		fs := flag.NewFlagSet("testwin-focus", flag.ExitOnError)
		dir := fs.String("dir", "", "testwin working directory (required)")
		_ = fs.Parse(os.Args[2:])
		var ok bool
		ok, err = focused(*dir)
		fmt.Println("focus:", ok)
		if err == nil && !ok {
			os.Exit(1)
		}
	case "inject":
		fs := flag.NewFlagSet("inject", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux IPC socket (required)")
		dir := fs.String("dir", "", "test window working directory (required; used to check focus)")
		mode := fs.String("mode", "chrome", "chrome (testwin) / term (termwin)")
		_ = fs.Parse(os.Args[2:])
		err = runInjectTest(*sock, *dir, *mode)
	case "virtualtest":
		fs := flag.NewFlagSet("virtualtest", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux IPC socket (required)")
		win := fs.String("win-dir", "", "Chrome test window working directory (required)")
		flags := fs.String("flag-dir", "", "directory used to synchronize with the script (required)")
		w := fs.Int("width", 1280, "virtual monitor width (same as helper-linux -virtual-size)")
		h := fs.Int("height", 720, "virtual monitor height")
		_ = fs.Parse(os.Args[2:])
		err = runVirtualTest(*sock, *win, *flags, *w, *h)
	case "monitors":
		var s string
		if s, err = monitors(); err == nil {
			fmt.Println(s)
		}
	case "keeptest":
		fs := flag.NewFlagSet("keeptest", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux IPC socket (required)")
		term := fs.String("term-dir", "", "terminal test window working directory (required)")
		win := fs.String("win-dir", "", "Chrome test window working directory (required)")
		flags := fs.String("flag-dir", "", "directory used to synchronize with the script (required)")
		clip := fs.String("clip-text", "clipboard method", "committed text sent with the clipboard method")
		_ = fs.Parse(os.Args[2:])
		err = runKeepTest(*sock, *term, *win, *flags, *clip)
	case "termwin", "termview", "termwin-log", "termwin-focus":
		fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
		dir := fs.String("dir", "", "working directory (required)")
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
			fmt.Println("focus:", ok)
			if err == nil && !ok {
				os.Exit(1)
			}
		}
	case "ibustest":
		fs := flag.NewFlagSet("ibustest", flag.ExitOnError)
		addr := fs.String("address", "", "address of an isolated ibus-daemon (required; never the real desktop's)")
		dir := fs.String("dir", "", "directory for the record files (required)")
		hold := fs.Duration("hold", 0, "time between restoring and disconnecting")
		initEngine := fs.String("engine", "anthy", "engine to set before the test")
		_ = fs.Parse(os.Args[2:])
		err = ibusTest(*addr, *dir, *initEngine, *hold)
	case "clipread":
		err = clipRead()
	case "ipc":
		fs := flag.NewFlagSet("ipc", flag.ExitOnError)
		sock := fs.String("socket", "", "helper-linux IPC socket (required)")
		dir := fs.String("dir", "", "output directory (required)")
		secs := fs.Int("seconds", 10, "seconds to receive")
		_ = fs.Parse(os.Args[2:])
		if *sock == "" || *dir == "" {
			fmt.Fprintln(os.Stderr, "specify -socket and -dir")
			os.Exit(2)
		}
		err = runIPC(*sock, *dir, *secs)
	case "portal", "mutter":
		fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
		dir := fs.String("dir", "", "output directory (required; give a temporary directory)")
		secs := fs.Int("seconds", 5, "seconds to record")
		enc := fs.String("encoder", "auto", "auto | x264 (gst x264enc) | va (gst vah264enc) | ffmpeg (raw video from gst, encoded with ffmpeg libx264)")
		virt := fs.String("virtual", "", "mutter only: record a virtual monitor (e.g. 1280x720) instead of the real monitor")
		_ = fs.Parse(os.Args[2:])
		if *dir == "" {
			fmt.Fprintln(os.Stderr, "specify -dir")
			os.Exit(2)
		}
		if os.Args[1] == "portal" {
			err = runPortal(*dir, *secs, *enc)
		} else {
			err = runMutter(*dir, *secs, *enc, *virt)
		}
	default:
		err = fmt.Errorf("unknown subcommand: %s", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "failed:", err)
		os.Exit(1)
	}
}

// ---- probe ----

func probe() error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("cannot connect to the session bus: %w", err)
	}
	defer conn.Close()
	sys, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Errorf("cannot connect to the system bus: %w", err)
	}
	defer sys.Close()

	fmt.Println("session bus:", os.Getenv("DBUS_SESSION_BUS_ADDRESS"), " own name:", conn.Names()[0])
	fmt.Println("own process:", selfSession())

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
			// Do not D-Bus-activate it (without a graphical session the portal hangs waiting to start)
			fmt.Println("  no owner (not running); moving on without D-Bus activation:", err)
			continue
		} else {
			var pid uint32
			_ = conn.BusObject().Call("org.freedesktop.DBus.GetConnectionUnixProcessID", 0, owner).Store(&pid)
			fmt.Printf("  owner %s pid=%d exe=%s\n", owner, pid, exe(pid))
			if pid != 0 {
				var sess dbus.ObjectPath
				err := sys.Object("org.freedesktop.login1", "/org/freedesktop/login1").
					Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, pid).Store(&sess)
				if err != nil {
					fmt.Println("  logind session: none (", err, ")")
				} else {
					so := sys.Object("org.freedesktop.login1", sess)
					var out []string
					for _, p := range []string{"Id", "Type", "Class", "Remote", "Service", "Seat", "State"} {
						v, err := so.GetProperty("org.freedesktop.login1.Session." + p)
						if err == nil {
							out = append(out, fmt.Sprintf("%s=%v", p, v.Value()))
						}
					}
					fmt.Println("  logind session:", strings.Join(out, " "))
				}
			}
		}
		obj := conn.Object(t.bus, dbus.ObjectPath(t.path))
		node, err := introspect.Call(obj)
		if err != nil {
			fmt.Println("  introspect failed:", err)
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
				fmt.Printf("  %s\n    methods: %s\n", want, strings.Join(ms, ", "))
				for _, p := range t.props {
					v, err := obj.GetProperty(want + "." + p)
					if err == nil {
						fmt.Printf("    %s = %v\n", p, v.Value())
					}
				}
			}
			if !found {
				fmt.Printf("  %s: none\n", want)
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
		return "? (" + err.Error() + ")"
	}
	return p
}

// ---- Method A: portal ----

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

// request calls a portal method and waits for the Request's Response signal.
// It returns the response code (0 success, 1 cancelled by the user, 2 other) and the results.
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
	// options is the last argument (a{sv}); add handle_token to it
	opts := args[len(args)-1].(map[string]dbus.Variant)
	opts["handle_token"] = dbus.MakeVariant(token)
	start := time.Now()
	var got dbus.ObjectPath
	if err := p.obj.Call(method, 0, args...).Store(&got); err != nil {
		return 0, nil, 0, fmt.Errorf("%s: %w", method, err)
	}
	if got != reqPath {
		return 0, nil, 0, fmt.Errorf("%s: unexpected Request path %s (expected %s)", method, got, reqPath)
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
			return 0, nil, time.Since(start), fmt.Errorf("%s: no response within %v", method, timeout)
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
			return fmt.Errorf("cannot get the version of %s: %w", in, err)
		}
		fmt.Printf("%s version=%v\n", in, v.Value())
	}

	tokenFile := filepath.Join(dir, "restore_token")
	restore := ""
	if b, err := os.ReadFile(tokenFile); err == nil {
		restore = strings.TrimSpace(string(b))
		fmt.Printf("using the saved restore_token (%d characters)\n", len(restore))
	} else {
		fmt.Println("no restore_token (first run); an approval dialog should appear")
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
	fmt.Println("session:", session)
	defer func() {
		_ = conn.Object(portalBus, session).Call("org.freedesktop.portal.Session.Close", 0).Err
		fmt.Println("closed the session")
	}()

	// 2. SelectDevices (keyboard 1 + pointer 2; persist_mode=2 keeps it valid until explicitly revoked)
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

	// 3. SelectSources (one monitor, cursor embedded in the video)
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

	// 4. Start (the approval dialog appears here; it does not if restore_token is valid)
	fmt.Println("calling Start (approve it on the desktop on the first run; waiting up to 120 seconds)")
	code, res, took, err := p.request(ifRD+".Start", 120*time.Second, session, "", map[string]dbus.Variant{})
	if err != nil {
		return err
	}
	fmt.Printf("Start: response=%d (%.2f s)\n", code, took.Seconds())
	if code != 0 {
		return fmt.Errorf("start was not approved (response=%d; 1 means cancelled)", code)
	}
	keys := make([]string, 0, len(res))
	for k := range res {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Println("results keys:", strings.Join(keys, ", "))
	if v, ok := res["devices"]; ok {
		fmt.Println("devices =", v.Value())
	}
	if v, ok := res["persist_mode"]; ok {
		fmt.Println("persist_mode (actual value) =", v.Value())
	}
	if v, ok := res["restore_token"]; ok {
		tok, _ := v.Value().(string)
		if err := os.WriteFile(tokenFile, []byte(tok+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Printf("saved the new restore_token to %s (0600) (%d characters; same as before=%v)\n", tokenFile, len(tok), tok == restore)
	} else {
		fmt.Println("no restore_token was returned")
	}
	node, w, h, err := firstStream(res["streams"])
	if err != nil {
		return err
	}
	fmt.Printf("PipeWire node %d (%dx%d)\n", node, w, h)

	// 5. Check that the input injection methods exist (without calling them)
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
				fmt.Println("input injection methods (not called):", strings.Join(ms, ", "))
			}
		}
	}

	// 6. Get the PipeWire connection (fd) with OpenPipeWireRemote and pass it to GStreamer
	var fd dbus.UnixFD
	if err := p.obj.Call(ifSC+".OpenPipeWireRemote", 0, session, map[string]dbus.Variant{}).Store(&fd); err != nil {
		return fmt.Errorf("OpenPipeWireRemote: %w", err)
	}
	f := os.NewFile(uintptr(fd), "pipewire-remote")
	defer f.Close()
	return record(dir, "portal", secs, enc, node, w, h, f)
}

// firstStream extracts the first node and its size from the streams (a(ua{sv})) in the Start results.
func firstStream(v dbus.Variant) (uint32, int32, int32, error) {
	list, ok := v.Value().([][]any)
	if !ok || len(list) == 0 || len(list[0]) != 2 {
		return 0, 0, 0, fmt.Errorf("unexpected streams format: %T %v", v.Value(), v.Value())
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

// ---- Method B: use the Mutter API directly ----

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

	fmt.Println("own process:", selfSession())
	rd := conn.Object("org.gnome.Mutter.RemoteDesktop", "/org/gnome/Mutter/RemoteDesktop")
	sc := conn.Object("org.gnome.Mutter.ScreenCast", "/org/gnome/Mutter/ScreenCast")
	for _, x := range []struct {
		o    dbus.BusObject
		prop string
	}{{rd, "org.gnome.Mutter.RemoteDesktop.Version"}, {rd, "org.gnome.Mutter.RemoteDesktop.SupportedDeviceTypes"}, {sc, "org.gnome.Mutter.ScreenCast.Version"}} {
		v, err := x.o.GetProperty(x.prop)
		if err != nil {
			return fmt.Errorf("cannot get %s: %w", x.prop, err)
		}
		fmt.Printf("%s = %v\n", x.prop, v.Value())
	}

	// 1. RemoteDesktop session
	var rdPath dbus.ObjectPath
	if err := rd.Call("org.gnome.Mutter.RemoteDesktop.CreateSession", 0).Store(&rdPath); err != nil {
		return fmt.Errorf("RemoteDesktop.CreateSession: %w", err)
	}
	fmt.Println("RemoteDesktop session:", rdPath)
	rds := conn.Object("org.gnome.Mutter.RemoteDesktop", rdPath)
	started := false
	defer func() {
		if started {
			err := rds.Call("org.gnome.Mutter.RemoteDesktop.Session.Stop", 0).Err
			fmt.Println("stopped the RemoteDesktop session", errString(err))
		}
	}()
	idv, err := rds.GetProperty("org.gnome.Mutter.RemoteDesktop.Session.SessionId")
	if err != nil {
		return fmt.Errorf("SessionId: %w", err)
	}
	sid, _ := idv.Value().(string)

	// 2. ScreenCast session (tied to the RemoteDesktop session)
	var scPath dbus.ObjectPath
	if err := sc.Call("org.gnome.Mutter.ScreenCast.CreateSession", 0, map[string]dbus.Variant{
		"remote-desktop-session-id": dbus.MakeVariant(sid),
	}).Store(&scPath); err != nil {
		return fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	fmt.Println("ScreenCast session:", scPath)
	scs := conn.Object("org.gnome.Mutter.ScreenCast", scPath)

	// 3. What to record (real monitor or virtual monitor)
	var stPath dbus.ObjectPath
	props := map[string]dbus.Variant{"cursor-mode": dbus.MakeVariant(uint32(1))} // 1 = embedded in the video
	if virtual != "" {
		err = scs.Call("org.gnome.Mutter.ScreenCast.Session.RecordVirtual", 0, props).Store(&stPath)
	} else {
		conn2 := connector(conn)
		fmt.Printf("RecordMonitor connector=%q\n", conn2)
		err = scs.Call("org.gnome.Mutter.ScreenCast.Session.RecordMonitor", 0, conn2, props).Store(&stPath)
	}
	if err != nil {
		return fmt.Errorf("Record: %w", err)
	}
	fmt.Println("stream:", stPath)
	if err := conn.AddMatchSignal(dbus.WithMatchObjectPath(stPath),
		dbus.WithMatchInterface("org.gnome.Mutter.ScreenCast.Stream")); err != nil {
		return err
	}

	// 4. Check that the input injection methods exist (without calling them)
	if n, err := introspect.Call(rds); err == nil {
		for _, in := range n.Interfaces {
			if in.Name == "org.gnome.Mutter.RemoteDesktop.Session" {
				var ms []string
				for _, m := range in.Methods {
					ms = append(ms, m.Name)
				}
				sort.Strings(ms)
				fmt.Println("RemoteDesktop.Session methods (Notify* are not called):", strings.Join(ms, ", "))
			}
		}
	}

	// 5. Start (the user checks whether an approval dialog appears)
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
			return errors.New("PipeWireStreamAdded did not arrive within 10 seconds")
		}
	}
	fmt.Printf("PipeWire node %d %.2f s after Start\n", node, time.Since(t0).Seconds())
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
	// The Mutter API does not hand out an fd; connect to the default PipeWire (this user's pipewire-0)
	return record(dir, "mutter", secs, enc, node, w, h, nil)
}

// connector returns the connector name of the first monitor from DisplayConfig.GetCurrentState, or "" if unavailable.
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
	return "(" + err.Error() + ")"
}

// ---- Recording (GStreamer child process) ----

func has(elem string) bool {
	return exec.Command("gst-inspect-1.0", "--exists", elem).Run() == nil
}

// record saves the PipeWire node as H.264 (Annex-B) in dir for secs seconds and checks it with ffprobe.
// If pw is not nil, it is passed to the child process as fd 3 as the PipeWire connection (the portal's fd).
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
	// Round the size to even numbers and fix 30 fps (no frames arrive when the screen does not change, so keepalive
	// fills in)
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
		// On Ice Lake (iHD), H.264 is only available in the low-power version (EncSliceLP), so use vah264lpenc when
		// vah264enc is missing
		elem := "vah264enc"
		if !has(elem) {
			elem = "vah264lpenc"
		}
		p := fmt.Sprintf("%s ! %s ! %s key-int-max=60 bitrate=6000 ! "+
			"video/x-h264,profile=constrained-baseline,stream-format=byte-stream ! filesink location=%s", src, strings.Replace(raw, "I420", "NV12", 1), elem, out)
		cmd = exec.Command("gst-launch-1.0", append([]string{"-e", "-q"}, strings.Fields(p)...)...)
	case "ffmpeg":
		if w <= 0 || h <= 0 {
			return errors.New("the ffmpeg path needs the video size (could not get the stream size)")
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
		return fmt.Errorf("unknown encoder: %s", enc)
	}
	if pw != nil {
		cmd.ExtraFiles = []*os.File{pw}
	}
	cmd.Stderr = os.Stderr
	fmt.Println("recording:", strings.Join(cmd.Args, " "))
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
		return fmt.Errorf("GStreamer exited early: %v", err)
	}
	_ = cmd.Process.Signal(os.Interrupt) // with -e it sends EOS before exiting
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
	fmt.Printf("CPU load (over %.1f s, 1 core = 100%%): gst-launch %.0f%%", wall, 100*cpu(cmd)/wall)
	if ff != nil {
		fmt.Printf(", ffmpeg %.0f%%", 100*cpu(ff)/wall)
	}
	if shell > 0 {
		fmt.Printf(", gnome-shell (pid %d) %.0f%%", shell, 100*float64(cpuTicks(shell)-shell0)/100/wall)
	}
	fmt.Println()
	pr, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,profile,width,height,nb_read_frames", "-of", "default=nw=1", out).CombinedOutput()
	st, _ := os.Stat(out)
	size := int64(0)
	if st != nil {
		size = st.Size()
	}
	fmt.Printf("output %s (%d bytes)\n%s", out, size, pr)
	if err != nil || size == 0 {
		return fmt.Errorf("cannot check the output: %v", err)
	}
	return nil
}

// shellPID returns the pid of the process providing org.gnome.Mutter.ScreenCast (gnome-shell), or 0 if unavailable.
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

// cpuTicks returns utime + stime from /proc/<pid>/stat (clock ticks, usually 100 Hz).
func cpuTicks(pid uint32) int64 {
	if pid == 0 {
		return 0
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	// comm may contain spaces, so count from after the last ')' (state is the third field)
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 13 {
		return 0
	}
	u, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return u + st
}

// selfSession returns this process's pid and a summary of the logind session it belongs to.
func selfSession() string {
	pid := uint32(os.Getpid())
	sys, err := dbus.ConnectSystemBus()
	if err != nil {
		return fmt.Sprintf("pid=%d (cannot connect to the system bus)", pid)
	}
	defer sys.Close()
	var sess dbus.ObjectPath
	if err := sys.Object("org.freedesktop.login1", "/org/freedesktop/login1").
		Call("org.freedesktop.login1.Manager.GetSessionByPID", 0, pid).Store(&sess); err != nil {
		return fmt.Sprintf("pid=%d no logind session (%v)", pid, err)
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
