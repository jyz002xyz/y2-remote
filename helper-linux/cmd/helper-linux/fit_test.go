package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// fitOpener opens sessions as mutter.Opener does without a physical monitor (virtual) or with one.
type fitOpener struct {
	fakeOpener
	virtual bool
	size    [2]int
	opened  []string
	last    *fitSession
}

func (o *fitOpener) CanFit(context.Context) bool { return o.virtual }
func (o *fitOpener) Fit(w, h int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.size = [2]int{w, h}
}
func (o *fitOpener) Open(context.Context) (backend.Session, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	st := backend.Stream{Width: 1280, Height: 720, Virtual: true, CursorMetadata: true}
	if o.size != ([2]int{}) {
		st.Width, st.Height, st.Resizable = o.size[0], o.size[1], true
	}
	o.opened = append(o.opened, fmt.Sprintf("%dx%d %v", st.Width, st.Height, st.Resizable))
	o.last = &fitSession{fakeSession: fakeSession{done: make(chan struct{})}, st: st}
	return o.last, nil
}

type fitSession struct {
	fakeSession
	smu sync.Mutex
	st  backend.Stream
}

func (s *fitSession) Stream() backend.Stream {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.st
}
func (s *fitSession) SetSize(w, h int) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.st.Width, s.st.Height = w, h
}

// fitEnv is a helper whose host has a virtual screen (or not), with a gateway.
func fitEnv(t *testing.T, virtual bool) (*serveEnv, *fitOpener) {
	t.Helper()
	e := newServeEnv(t)
	e.again(t)
	o := &fitOpener{virtual: virtual}
	e.h.opener = o
	e.h.enc = &video.Encoder{Capture: "y2-capture"}
	e.connect()
	return e, o
}

// again ends the connection, so that connect can make another one.
func (e *serveEnv) again(t *testing.T) {
	t.Helper()
	e.gw.Close()
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not end")
	}
}

func (e *serveEnv) screen(w, h int) {
	e.t.Helper()
	if err := e.gw.Send(&ipc.Control{Kind: ipc.CtrlSetScreen, Width: w, Height: h}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *serveEnv) canFit() bool {
	return slices.Contains(e.gw.Remote().Capabilities, ipc.CapFitScreen)
}

// The capability is declared only for a virtual monitor that y2-capture records
func TestFitDeclared(t *testing.T) {
	e, _ := fitEnv(t, true)
	if !e.canFit() {
		t.Fatal("not declared")
	}
	for _, c := range []struct {
		name   string
		change func()
	}{
		{"no y2-capture", func() { e.h.enc.Capture = "" }},
		{"broken y2-capture", func() { e.h.enc.Capture = "y2-capture"; e.h.captureBroken.Store(true) }},
		{"no picture before", func() { e.h.captureBroken.Store(false); e.h.noFit.Store(true) }},
		{"a real monitor", func() { e.h.noFit.Store(false); e.h.opener.(*fitOpener).virtual = false }},
		{"another backend", func() { e.h.opener = &fakeOpener{} }},
	} {
		e.again(t)
		c.change()
		e.connect()
		if e.canFit() {
			t.Errorf("%s: declared", c.name)
		}
	}
}

// Without set_screen, and after set_screen 0 x 0, the monitor is the one that it was before there was set_screen
func TestFitSizes(t *testing.T) {
	e, o := fitEnv(t, true)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.screen(640, 984)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.screen(0, 0)
	e.start()
	e.send(ipc.CtrlCaptureStop)
	e.screen(640, 984) // forgotten when the gateway connects again
	e.again(t)
	e.connect()
	e.start()
	if got := strings.Join(o.opened, ", "); got != "1280x720 false, 640x984 true, 1280x720 false, 1280x720 false" {
		t.Fatal(got)
	}
}

// While the screen is shared, only y2-capture is started again, and the session learns the size with the first picture
// of it: until then, clicks go to the monitor as it was
func TestFitWhileShared(t *testing.T) {
	e, o := fitEnv(t, true)
	infos, outs := make(chan func(video.Info), 1), make(chan func(video.Frame) error, 1)
	e.h.runVideo = func(ctx context.Context, _ backend.Stream, info func(video.Info), out func(video.Frame) error) error {
		infos <- info
		outs <- out
		<-ctx.Done()
		return nil
	}
	e.screen(640, 984)
	e.start()
	info := <-infos
	e.screen(960, 446)
	info(video.Info{ScreenWidth: 960, ScreenHeight: 446, Width: 960, Height: 446, FPS: 30, Encoder: "x264enc"})
	if v := e.waitFor(ipc.CtrlVideoInfo); v.Width != 960 {
		t.Fatalf("%+v", v)
	}
	if st := o.last.Stream(); st.Width != 640 || st.Height != 984 {
		t.Fatalf("the size changed before a picture came: %+v", st)
	}
	if err := (<-outs)(video.Frame{Keyframe: true, Data: []byte{0, 0, 0, 1, 0x65}}); err != nil {
		t.Fatal(err)
	}
	if st := o.last.Stream(); st.Width != 960 || st.Height != 446 || len(o.opened) != 1 {
		t.Fatalf("%+v, opened %q", st, o.opened)
	}
}

// y2-capture itself is asked for the size: at the start, after a change, and in the next period of screen sharing
func TestFitCaptureSize(t *testing.T) {
	e, _ := fitEnv(t, true)
	dir := t.TempDir()
	logf, bin := filepath.Join(dir, "log"), filepath.Join(dir, "y2-capture")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\necho \"$*\" >> "+logf+"\nread -r line\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.h.enc.Capture, e.h.enc.Choice, e.h.enc.Params = bin, video.X264, video.Params{FPS: 30}
	e.h.enc.Log, e.h.enc.Has = e.h.log, func(string) bool { return true }
	e.h.runVideo = nil
	runs := func(want ...string) {
		t.Helper()
		var got []string
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			got = nil
			b, _ := os.ReadFile(logf)
			for _, m := range regexp.MustCompile(`--size (\S+)`).FindAllStringSubmatch(string(b), -1) {
				got = append(got, m[1])
			}
			if slices.Equal(got, want) {
				return
			}
		}
		t.Fatalf("%q, want %q", got, want)
	}
	e.screen(640, 984)
	e.start()
	runs("640x984")
	e.screen(960, 446)
	runs("640x984", "960x446")
	e.send(ipc.CtrlCaptureStop)
	e.screen(320, 320)
	e.start()
	runs("640x984", "960x446", "320x320")
}

// A real monitor is never resized, whatever the gateway sends
func TestFitRealMonitor(t *testing.T) {
	e, o := fitEnv(t, false)
	e.screen(640, 984)
	e.start()
	if o.size != ([2]int{}) || o.opened[0] != "1280x720 false" {
		t.Fatalf("%v %q", o.size, o.opened)
	}
}

// No picture at a chosen size: the next connection goes back to the usual size, and y2-capture is not given up for it
func TestFitNoPicture(t *testing.T) {
	e, _ := fitEnv(t, true)
	e.h.runVideo = func(context.Context, backend.Stream, func(video.Info), func(video.Frame) error) error {
		return video.ErrCaptureBroken
	}
	e.screen(640, 984)
	e.send(ipc.CtrlCaptureStart)
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection was not closed")
	}
	if !e.h.noFit.Load() || e.h.captureBroken.Load() {
		t.Fatalf("noFit %v, captureBroken %v", e.h.noFit.Load(), e.h.captureBroken.Load())
	}
	e.connect()
	if e.canFit() {
		t.Fatal("still declared")
	}
}
