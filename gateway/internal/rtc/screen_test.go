package rtc

import (
	"fmt"
	"strings"
	"testing"
)

// The server hears which size of the screen a page asks for; the helper gets nothing directly
func TestSetScreenIsReported(t *testing.T) {
	sink := &recSink{}
	p := testPeer(sink, InputRate)
	if err := send(t, p, LabelControl, `{"type":"set_screen","width":640,"height":984}`); err != nil {
		t.Fatalf("without a hook: %v", err)
	}
	var got []string
	p.hooks.OnScreen = func(w, h int) { got = append(got, fmt.Sprintf("%dx%d", w, h)) }
	for _, m := range []string{`"width":640,"height":984`, `"width":0,"height":0`, `"width":3840,"height":2160`} {
		if err := send(t, p, LabelControl, `{"type":"set_screen",`+m+`}`); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range []string{`"width":640`, `"width":641,"height":984`, `"width":3842,"height":984`, `"width":-640,"height":-984`,
		`"width":640,"height":984,"active":true`, `"width":640,"height":984,"fps":30`, `"width":640,"height":984,"mode":"x"`} {
		if err := send(t, p, LabelControl, `{"type":"set_screen",`+m+`}`); err == nil {
			t.Errorf("accepted: %s", m)
		}
	}
	if s := strings.Join(got, " "); s != "640x984 0x0 3840x2160" || len(sink.sent()) != 0 {
		t.Errorf("reported %s; sent %v", s, sink.sent())
	}
}
