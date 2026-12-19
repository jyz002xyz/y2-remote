// cursorprobe is the parent of the y2-capture stage 0 prototype (2026-12-15). It captures a virtual monitor with
// cursor-mode=metadata in a ScreenCast-only Mutter session (no RemoteDesktop session, so it has no way to inject
// input), and runs the C prototype (capture/out/y2-cursor-probe) with the PipeWire node ID. The prototype's standard
// output is passed through as is.
//
//	go run ./cmd/cursorprobe -probe ../capture/out/y2-cursor-probe -seconds 60 [-size 1280x720] [-dump-dir DIR]
//
// When it ends (the prototype exits, Ctrl-C, or the session is closed from outside), it stops the ScreenCast session
// (the virtual monitor disappears). It can also read an existing monitor such as -monitor Meta-0 (e.g. the resident
// helper's virtual monitor); it only reads it and does not touch the session that created that monitor.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend/mutter"
)

const (
	scBus     = "org.gnome.Mutter.ScreenCast"
	scPath    = "/org/gnome/Mutter/ScreenCast"
	scIface   = "org.gnome.Mutter.ScreenCast"
	scSession = "org.gnome.Mutter.ScreenCast.Session"
	scStream  = "org.gnome.Mutter.ScreenCast.Stream"
)

func main() {
	probe := flag.String("probe", "../capture/out/y2-cursor-probe", "path to the C prototype")
	seconds := flag.Int("seconds", 30, "seconds to capture (1-3600)")
	size := flag.String("size", "1280x720", "virtual monitor size")
	refresh := flag.Float64("refresh", 30, "virtual monitor refresh rate")
	cursor := flag.String("cursor", mutter.CursorMetadata, "cursor handling (metadata / embedded / hidden)")
	dumpDir := flag.String("dump-dir", "", "directory to write cursor shape images to (empty: do not write)")
	monitor := flag.String("monitor", "", "connector name of an existing monitor (e.g. Meta-0); if set, no virtual monitor is created and it is read with RecordMonitor")
	flag.Parse()
	if err := run(*probe, *seconds, *size, *refresh, *cursor, *dumpDir, *monitor); err != nil {
		fmt.Fprintln(os.Stderr, "cursorprobe:", err)
		os.Exit(1)
	}
}

func run(probe string, seconds int, size string, refresh float64, cursor, dumpDir, monitor string) error {
	if seconds < 1 || seconds > 3600 {
		return errors.New("-seconds must be 1-3600")
	}
	var w, h int
	if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil || w <= 0 || h <= 0 || w > 8192 || h > 8192 {
		return fmt.Errorf("cannot parse -size %q", size)
	}
	props, err := mutter.VirtualPropertiesCursor(w, h, refresh, cursor)
	if err != nil {
		return err
	}
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return fmt.Errorf("cannot connect to the session bus: %w", err)
	}
	defer conn.Close()

	var sp dbus.ObjectPath
	if err := conn.Object(scBus, scPath).Call(scIface+".CreateSession", 0, map[string]dbus.Variant{}).Store(&sp); err != nil {
		return fmt.Errorf("ScreenCast.CreateSession: %w", err)
	}
	sess := conn.Object(scBus, sp)
	started := false
	defer func() {
		if started {
			if err := sess.Call(scSession+".Stop", 0).Err; err != nil {
				fmt.Fprintln(os.Stderr, "cursorprobe: Stop:", err)
			} else {
				fmt.Fprintln(os.Stderr, "cursorprobe: stopped the ScreenCast session")
			}
		}
	}()
	var stp dbus.ObjectPath
	if monitor != "" {
		// Read an existing monitor (pass only cursor-mode; modes is for virtual monitors)
		if err := sess.Call(scSession+".RecordMonitor", 0, monitor, map[string]dbus.Variant{
			"cursor-mode": props["cursor-mode"],
		}).Store(&stp); err != nil {
			return fmt.Errorf("RecordMonitor(%q): %w", monitor, err)
		}
	} else if err := sess.Call(scSession+".RecordVirtual", 0, props).Store(&stp); err != nil {
		return fmt.Errorf("RecordVirtual: %w", err)
	}
	sig := make(chan *dbus.Signal, 16)
	conn.Signal(sig)
	for _, m := range [][]dbus.MatchOption{
		{dbus.WithMatchObjectPath(stp), dbus.WithMatchInterface(scStream)},
		{dbus.WithMatchObjectPath(sp), dbus.WithMatchInterface(scSession)},
	} {
		if err := conn.AddMatchSignal(m...); err != nil {
			return err
		}
	}
	if err := sess.Call(scSession+".Start", 0).Err; err != nil {
		return fmt.Errorf("ScreenCast.Session.Start: %w", err)
	}
	started = true

	var node uint32
	timeout := time.After(10 * time.Second)
wait:
	for {
		select {
		case v := <-sig:
			if v.Path == stp && v.Name == scStream+".PipeWireStreamAdded" && len(v.Body) == 1 {
				node, _ = v.Body[0].(uint32)
				break wait
			}
			if v.Path == sp && v.Name == scSession+".Closed" {
				started = false
				return errors.New("the session was closed right after starting")
			}
		case <-timeout:
			return errors.New("no PipeWire stream was announced within 10 seconds")
		}
	}
	if monitor != "" {
		fmt.Fprintf(os.Stderr, "cursorprobe: monitor %s, cursor-mode=%s, PipeWire node %d\n", monitor, cursor, node)
	} else {
		fmt.Fprintf(os.Stderr, "cursorprobe: virtual monitor %dx%d, cursor-mode=%s, PipeWire node %d\n", w, h, cursor, node)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	args := []string{"--node", strconv.FormatUint(uint64(node), 10), "--seconds", strconv.Itoa(seconds)}
	if dumpDir != "" {
		args = append(args, "--dump-dir", dumpDir)
	}
	cmd := exec.Command(probe, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			_ = cmd.Process.Signal(syscall.SIGTERM)
		case v := <-sig:
			if v.Path == sp && v.Name == scSession+".Closed" {
				fmt.Fprintln(os.Stderr, "cursorprobe: the session was closed from outside")
				started = false
				_ = cmd.Process.Signal(syscall.SIGTERM)
			}
		}
	}
}
