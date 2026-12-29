package ipc

import (
	"path/filepath"
	"testing"

	proto "github.com/jyz002xyz/y2-remote/ipc"
)

func TestSetScreen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	got, stopHelper := recordingHelper(t, path, []string{proto.CapCaptureOnDemand, proto.CapFitScreen})
	defer stopHelper()
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)

	l.SetScreen(0, 0)
	l.SetCapture(true) // the usual size: the same messages as without fit_screen
	expectSeq(t, got, proto.CtrlCaptureStart)
	l.SetScreen(640, 984) // from the usual size: start again
	expectSeq(t, got, proto.CtrlCaptureStop, "screen:640x984", proto.CtrlCaptureStart)
	l.SetScreen(640, 984)
	expectSeq(t, got)
	l.SetScreen(960, 446) // between chosen sizes: only the size
	expectSeq(t, got, "screen:960x446")
	l.SetScreen(0, 0)
	expectSeq(t, got, proto.CtrlCaptureStop, "screen:0x0", proto.CtrlCaptureStart)
	l.SetCapture(false)
	expectSeq(t, got, proto.CtrlCaptureStop)
	l.SetScreen(640, 984) // nobody watches: told with the next start, and nothing starts by itself
	expectSeq(t, got)
	l.SetScreen(960, 446)
	l.SetCapture(true)
	expectSeq(t, got, "screen:960x446", proto.CtrlCaptureStart)
}

// The size is told again to a helper that connects again, and never to one that cannot change it
func TestSetScreenHelpers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "helper.sock")
	fits := []string{proto.CapCaptureOnDemand, proto.CapFitScreen}
	got, stopHelper := recordingHelper(t, path, fits)
	defer func() { stopHelper() }()
	l, stop := runLink(t, path)
	defer stop()
	waitConnected(t, l)
	l.SetScreen(640, 984)
	l.SetCapture(true)
	expectSeq(t, got, "screen:640x984", proto.CtrlCaptureStart)

	stopHelper()
	got, stopHelper = recordingHelper(t, path, fits)
	if k := next(t, got); k != "screen:640x984" {
		t.Fatal(k)
	}
	expectSeq(t, got, proto.CtrlCaptureStart)

	stopHelper()
	got, stopHelper = recordingHelper(t, path, []string{proto.CapCaptureOnDemand})
	expectSeq(t, got, proto.CtrlCaptureStart)
	l.SetScreen(960, 446)
	l.SetScreen(0, 0)
	expectSeq(t, got)
}
