package main

// clipread prints the SHA-256 and length of the clipboard content (text) (never the content itself).
// It reads it with SelectionRead of a Mutter RemoteDesktop session (no input, no screen capture).
// GNOME's Mutter does not support the Wayland clipboard reading protocol (data-control), so wl-paste creates a
// temporary window that steals focus. This method avoids that.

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
		fmt.Println("clipboard: no text (", err, ")")
		return nil
	}
	f := os.NewFile(uintptr(fd), "selection")
	defer f.Close()
	_ = f.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, err := io.ReadAll(io.LimitReader(f, 16<<20))
	if err != nil && !errors.Is(err, os.ErrDeadlineExceeded) {
		return err
	}
	fmt.Printf("clipboard: sha256=%x length=%d bytes\n", sha256.Sum256(b), len(b))
	return nil
}
