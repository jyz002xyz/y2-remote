package server

import (
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestScreenSize(t *testing.T) {
	for v, want := range map[string][2]int{
		"640x984": {640, 984}, "3840x2160": {3840, 2160}, "320x320": {320, 320},
		"": {}, "0x0": {}, "640": {}, "640x": {}, "x984": {}, "641x984": {}, "318x984": {}, "3842x984": {}, "3840x2162": {},
		"640x984x1": {}, "640x984 ": {}, " 640x984": {}, "+640x984": {}, "0640x984": {}, "-640x-984": {}, "640X984": {},
		"99999999999999999999x640": {},
	} {
		if got := screenSize(v); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

// step waits for the next capture_start, capture_stop or set_screen that the helper gets ("" if none comes).
func (r *soundRig) step(wait time.Duration) string {
	deadline := time.After(wait)
	for {
		select {
		case m := <-r.h.got:
			c, ok := m.(*ipc.Control)
			if !ok {
				continue
			}
			switch c.Kind {
			case ipc.CtrlSetScreen:
				return fmt.Sprintf("screen %dx%d", c.Width, c.Height)
			case ipc.CtrlCaptureStart, ipc.CtrlCaptureStop:
				return c.Kind
			}
		case <-deadline:
			return ""
		}
	}
}

func (r *soundRig) steps(t *testing.T, want ...string) {
	t.Helper()
	for i, w := range want {
		if got := r.step(5 * time.Second); got != w {
			t.Fatalf("step %d: %q, want %q", i, got, w)
		}
	}
	if got := r.step(200 * time.Millisecond); got != "" {
		t.Fatalf("then %q", got)
	}
}

func (d *soundDevice) say(t *testing.T, s string) {
	t.Helper()
	if err := d.ctl.SendText(s); err != nil {
		t.Fatal(err)
	}
}

func TestFitScreen(t *testing.T) {
	caps := []string{ipc.CapCaptureOnDemand, ipc.CapFitScreen}
	r := newSoundRig(t, base(), caps...)
	if m := r.helperStatusMsg(); m["fit_screen"] != true {
		t.Fatalf("%v", m)
	}
	r.query = "?" + url.Values{"screen": {"640x984"}}.Encode()
	d := r.device(t)
	r.steps(t, "screen 640x984", ipc.CtrlCaptureStart)
	d.say(t, `{"type":"set_screen","width":960,"height":446}`)
	r.steps(t, "screen 960x446")
	for _, bad := range []string{
		`{"type":"set_screen","width":961,"height":446}`, `{"type":"set_screen","width":960}`,
		`{"type":"set_screen","width":99999,"height":99999}`, `{"type":"set_screen","width":640,"height":984,"active":true}`,
	} {
		d.say(t, bad)
	}
	r.steps(t)

	// the next device did not switch it on: the usual size, whatever the replaced one still says
	old := r.current()
	r.query = ""
	d = r.device(t)
	r.steps(t, ipc.CtrlCaptureStop, "screen 0x0", ipc.CtrlCaptureStart)
	r.setScreen(old, [2]int{640, 984})
	r.steps(t)

	// sharing that was stopped on the host does not start again because a device was turned
	r.h.send(t, &ipc.Control{Kind: ipc.CtrlCaptureClosed, Reason: ipc.CaptureClosedExternal})
	r.steps(t, ipc.CtrlCaptureStop)
	d.say(t, `{"type":"set_screen","width":640,"height":984}`)
	r.steps(t)
}

func (r *soundRig) current() *session {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}
