package server

import (
	"fmt"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"

	"github.com/jyz002xyz/y2-remote/ipc"
)

func (d *soundDevice) watch(t *testing.T, on bool) {
	t.Helper()
	if err := d.ctl.SendText(fmt.Sprintf(`{"type":"watch_field","active":%v}`, on)); err != nil {
		t.Fatal(err)
	}
}

// fieldAskedFor waits for the next watch_field that the helper gets ("" : none for a while).
func (r *soundRig) fieldAskedFor(t *testing.T, want string) {
	t.Helper()
	wait := 5 * time.Second
	if want == "" {
		wait = 200 * time.Millisecond
	}
	got := ""
	if c := r.h.nextControl(t, ipc.CtrlWatchField, wait); c != nil {
		got = fmt.Sprint(*c.Active)
	}
	if got != want {
		t.Fatalf("watch_field %q, want %q", got, want)
	}
}

// told sends text_field from the helper and reports whether the page gets it.
func (r *soundRig) told(t *testing.T, got chan string) bool {
	t.Helper()
	for len(got) > 0 {
		<-got
	}
	r.h.send(t, &ipc.Control{Kind: ipc.CtrlTextField, Active: new(true)})
	for wait := time.After(300 * time.Millisecond); ; {
		select {
		case m := <-got:
			if m == `{"active":true,"type":"text_field"}` {
				return true
			}
		case <-wait:
			return false
		}
	}
}

func (d *soundDevice) messages() chan string {
	c := make(chan string, 100)
	d.ctl.OnMessage(func(m webrtc.DataChannelMessage) {
		select {
		case c <- string(m.Data):
		default:
		}
	})
	return c
}

// The helper is asked only while the page wants to know, again in every screen sharing period, and what it says unasked
// does not reach the page
func TestTextFieldAsked(t *testing.T) {
	r := newSoundRig(t, base(), ipc.CapTextField)
	d := r.device(t)
	got := d.messages()
	r.fieldAskedFor(t, "")
	if r.told(t, got) {
		t.Fatal("told without asking")
	}
	d.watch(t, true)
	r.fieldAskedFor(t, "true")
	if !r.told(t, got) {
		t.Fatal("not told")
	}
	d.watch(t, true)
	r.fieldAskedFor(t, "")
	r.pushHelperState() // a new screen sharing period
	r.fieldAskedFor(t, "true")
	r.setStopped(ipc.CaptureClosedExternal) // the stop button on the host
	if r.told(t, got) {
		t.Fatal("told after the stop on the host")
	}
	r.setStopped("")
	d.watch(t, false)
	r.fieldAskedFor(t, "false")
	if r.told(t, got) {
		t.Fatal("told after switching off")
	}

	// The end of the connection, and another device taking over
	d.watch(t, true)
	r.fieldAskedFor(t, "true")
	_ = d.ws.CloseNow()
	r.fieldAskedFor(t, "false")
	d = r.device(t)
	d.watch(t, true)
	r.fieldAskedFor(t, "true")
	r.device(t)
	r.fieldAskedFor(t, "false")
}

// Neither a helper that is trusted less nor one that cannot say is asked
func TestTextFieldNotAvailable(t *testing.T) {
	low := base()
	low.HelperTrust = HelperTrustLow
	for name, r := range map[string]*soundRig{
		"trusted less": newSoundRig(t, low, ipc.CapTextField),
		"cannot say":   newSoundRig(t, base(), ipc.CapSound),
	} {
		if r.helperStatusMsg()["text_field"] != false {
			t.Errorf("%s: offered to the page", name)
		}
		d := r.device(t)
		got := d.messages()
		d.watch(t, true)
		r.fieldAskedFor(t, "")
		if r.told(t, got) {
			t.Errorf("%s: told", name)
		}
	}
	if r := newSoundRig(t, base(), ipc.CapTextField); r.helperStatusMsg()["text_field"] != true {
		t.Error("not offered")
	}
}
