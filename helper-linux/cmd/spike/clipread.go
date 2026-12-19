package main

// clipread は、クリップボードの内容（テキスト）の SHA-256 と長さを表示する（内容そのものは表示しない）。
// Mutter の RemoteDesktop のセッション（入力・画面の取得はしない）の SelectionRead で読む。
// GNOME の Mutter は Wayland のクリップボードの読み取りのプロトコル（data-control）に対応していないため、
// wl-paste はフォーカスを奪う一時的なウィンドウを作る。それを避けるため、この方法を使う。

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

func clipRead() error {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return err
	}
	defer conn.Close()
	const rdBus, rdPath = "org.gnome.Mutter.RemoteDesktop", "/org/gnome/Mutter/RemoteDesktop"
	var sp dbus.ObjectPath
	if err := conn.Object(rdBus, rdPath).Call(rdBus+".CreateSession", 0).Store(&sp); err != nil {
		return fmt.Errorf("CreateSession: %w", err)
	}
	s := conn.Object(rdBus, sp)
	if err := s.Call(rdBus+".Session.Start", 0).Err; err != nil {
		return fmt.Errorf("Start: %w", err)
	}
	defer s.Call(rdBus+".Session.Stop", 0)
	if err := s.Call(rdBus+".Session.EnableClipboard", 0, map[string]dbus.Variant{}).Err; err != nil {
		return fmt.Errorf("EnableClipboard: %w", err)
	}
	var fd dbus.UnixFD
	if err := s.Call(rdBus+".Session.SelectionRead", 0, "text/plain;charset=utf-8").Store(&fd); err != nil {
		fmt.Println("クリップボード: テキストなし（", err, "）")
		return nil
	}
	f := os.NewFile(uintptr(fd), "selection")
	defer f.Close()
	_ = f.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, err := io.ReadAll(io.LimitReader(f, 16<<20))
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	fmt.Printf("クリップボード: sha256=%x 長さ=%d バイト\n", sha256.Sum256(b), len(b))
	return nil
}
