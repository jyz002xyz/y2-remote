package main

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/helper-linux/internal/backend"
	"github.com/jyz002xyz/y2-remote/helper-linux/internal/video"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// newNoPictureEnv is newServeEnv with a gateway that understands no_picture.
func newNoPictureEnv(t *testing.T) *serveEnv {
	e := newServeEnv(t)
	e.reconnect(ipc.CapNoPicture)
	e.h.noPictureEvery = 20 * time.Millisecond
	return e
}

// reconnect ends the connection and connects a gateway that declares caps.
func (e *serveEnv) reconnect(caps ...string) {
	e.gw.Close()
	<-e.done
	e.caps = caps
	e.connect()
}

// noneOf fails if a control of the kind comes within d.
func (e *serveEnv) noneOf(kind string, d time.Duration) {
	e.t.Helper()
	end := time.After(d)
	for {
		select {
		case c, ok := <-e.ctls:
			if !ok {
				return
			}
			if c.Kind == kind {
				e.t.Fatalf("got %+v", c)
			}
		case <-end:
			return
		}
	}
}

func off(v bool, err error) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return v, err }
}

func TestNoPictureStartFailed(t *testing.T) {
	for name, c := range map[string]struct {
		off  func(context.Context) (bool, error)
		want string
	}{
		"the display is on":                {off(false, nil), ipc.NoPictureFailed},
		"the display is off":               {off(true, nil), ipc.NoPictureDisplayOff},
		"the display's state is not known": {off(true, errors.New("no session bus")), ipc.NoPictureFailed},
	} {
		t.Run(name, func(t *testing.T) {
			e := newNoPictureEnv(t)
			e.h.displayOff = c.off
			e.opener.err = errors.New("no session")
			e.send(ipc.CtrlCaptureStart)
			if r := e.waitFor(ipc.CtrlNoPicture).Reason; r != c.want {
				t.Fatalf("reason %s, want %s", r, c.want)
			}
		})
	}
}

func TestNoPictureVideoFailed(t *testing.T) {
	e := newNoPictureEnv(t)
	e.h.runVideo = func(context.Context, backend.Stream, func(video.Info), func(video.Frame) error) error {
		return errors.New("the encoder ended")
	}
	e.send(ipc.CtrlCaptureStart)
	if r := e.waitFor(ipc.CtrlNoPicture).Reason; r != ipc.NoPictureFailed {
		t.Fatalf("reason %s", r)
	}
	<-e.done // the connection is closed, as before
}

// The fallback to drawing the cursor into the video is not a failure that the client should hear about
func TestNoPictureNotForFallback(t *testing.T) {
	e := newNoPictureEnv(t)
	e.h.runVideo = func(context.Context, backend.Stream, func(video.Info), func(video.Frame) error) error {
		return video.ErrCaptureBroken
	}
	e.send(ipc.CtrlCaptureStart)
	e.noneOf(ipc.CtrlNoPicture, 300*time.Millisecond)
}

func TestNoPictureDisplayOff(t *testing.T) {
	var isOff atomic.Bool
	e := newNoPictureEnv(t)
	e.h.displayOff = func(context.Context) (bool, error) { return isOff.Load(), nil }
	e.start()
	e.noneOf(ipc.CtrlNoPicture, 100*time.Millisecond) // on, and no frame: the reason is not known
	isOff.Store(true)
	if r := e.waitFor(ipc.CtrlNoPicture).Reason; r != ipc.NoPictureDisplayOff {
		t.Fatalf("reason %s", r)
	}
	e.noneOf(ipc.CtrlNoPicture, 100*time.Millisecond) // told once
}

// Once a frame came, the display going off is not "no picture"
func TestNoPictureNotAfterFrame(t *testing.T) {
	e := newNoPictureEnv(t)
	e.h.displayOff = off(true, nil)
	e.h.runVideo = func(ctx context.Context, _ backend.Stream, _ func(video.Info), out func(video.Frame) error) error {
		if err := out(video.Frame{Keyframe: true, Data: []byte{0, 0, 0, 1, 0x65}}); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
	e.start()
	e.noneOf(ipc.CtrlNoPicture, 200*time.Millisecond)
}

// An older gateway would close the connection on an unknown message
func TestNoPictureOldGateway(t *testing.T) {
	e := newNoPictureEnv(t)
	e.reconnect()
	e.h.displayOff = off(true, nil)
	e.opener.err = errors.New("no session")
	e.send(ipc.CtrlCaptureStart)
	e.noneOf(ipc.CtrlNoPicture, 200*time.Millisecond)
	e.opener.err = nil
	e.start()
	e.noneOf(ipc.CtrlNoPicture, 200*time.Millisecond)

	e.h.runVideo = func(context.Context, backend.Stream, func(video.Info), func(video.Frame) error) error {
		return errors.New("the encoder ended")
	}
	e.reconnect()
	e.send(ipc.CtrlCaptureStart)
	e.noneOf(ipc.CtrlNoPicture, 200*time.Millisecond)
	<-e.done
}

// A virtual monitor is not a display that could be off: what the real displays do says nothing about it
func TestNoPictureVirtualMonitor(t *testing.T) {
	var asked atomic.Int32
	h := newTestHelper(t, "clipboard", nil, nil)
	h.noPictureEvery = 10 * time.Millisecond
	h.displayOff = func(context.Context) (bool, error) { asked.Add(1); return false, nil }
	hc, gc := net.Pipe()
	go func() {
		_, _ = ipc.Handshake(gc, ipc.Hello{Role: ipc.RoleGateway, Capabilities: []string{ipc.CapNoPicture}}, 3*time.Second)
	}()
	c, err := ipc.Handshake(hc, ipc.Hello{Role: ipc.RoleHelper, Platform: ipc.PlatformMock}, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for virtual, want := range map[bool]bool{true: false, false: true} {
		asked.Store(0)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		h.watchFirstFrame(ctx, c, backend.Stream{Virtual: virtual}, new(atomic.Bool))
		cancel()
		if got := asked.Load() > 0; got != want {
			t.Errorf("virtual %v: asked whether the display is off: %v", virtual, got)
		}
	}
}
