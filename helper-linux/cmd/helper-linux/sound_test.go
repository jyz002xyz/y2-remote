package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func (e *serveEnv) setSound(on bool) {
	e.t.Helper()
	if err := e.gw.Send(&ipc.Control{Kind: ipc.CtrlSetSound, Active: &on}); err != nil {
		e.t.Fatal(err)
	}
}

// With sound = false in the helper's own settings, no gateway gets any
func TestSoundRefused(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "y2-capture")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if !soundUsable(true, bin) || soundUsable(false, bin) || soundUsable(true, bin+"x") {
		t.Error("wrong soundUsable")
	}
	e := newServeEnv(t)
	e.h.runSound = func(context.Context, func(uint64, []byte) error) error {
		t.Error("recorded")
		return errors.New("no")
	}
	if e.gw.Remote().Has(ipc.CapSound) {
		t.Error("declared")
	}
	e.start()
	e.setSound(true)
	if *e.waitFor(ipc.CtrlSoundState).Active {
		t.Error("sound_state true")
	}
}

// Nothing is recorded before it is asked for, and nothing after "off", after the end of the screen sharing, or when the
// screen is not shared at all.
func TestSound(t *testing.T) {
	e := newServeEnv(t)
	var recording, runs atomic.Int32
	fail := make(chan error)
	e.h.canSound = true
	e.h.runSound = func(ctx context.Context, out func(uint64, []byte) error) error {
		runs.Add(1)
		recording.Add(1)
		defer recording.Add(-1)
		if err := out(0, []byte{0xfc}); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case err := <-fail:
			return err
		}
	}
	state := func(want bool, recs int32) {
		t.Helper()
		if got := *e.waitFor(ipc.CtrlSoundState).Active; got != want {
			t.Fatalf("sound_state %v, want %v", got, want)
		}
		if n := recording.Load(); n != recs {
			t.Fatalf("%d recordings, want %d", n, recs)
		}
	}

	e.setSound(true)
	state(false, 0) // the screen is not shared
	e.start()
	if runs.Load() != 0 {
		t.Fatal("recorded without being asked")
	}
	e.setSound(true)
	state(true, 1)
	e.setSound(true)
	state(true, 1) // still one
	e.setSound(false)
	state(false, 0)

	e.setSound(true)
	state(true, 1)
	fail <- errors.New("lost")
	state(false, 0)
	e.setSound(true) // can be asked for again
	state(true, 1)

	e.send(ipc.CtrlCaptureStop)
	e.setSound(false)
	state(false, 0)
	e.start() // a new period starts without sound
	if n := runs.Load(); n != 3 {
		t.Fatalf("%d runs", n)
	}
}
