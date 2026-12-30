package main

// Interruptions of the connection between a real browser and the gateway (added 2026-12-26). The page reaches the
// gateway's ICE port only through a UDP relay in this process, which can drop either direction. What was typed, clicked,
// pasted or being sent when the gateway noticed the interruption must not reach the helper once the connection is back
// (the input channel retransmits it), nothing may stay held down, and input must work again shortly afterwards: also
// when the page does not answer the gateway's question, and with a page of an older version that does not know it.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	interruptICE  string // -interrupt: the gateway's ICE address
	interruptMock string // -interrupt-mock-log: the mock helper's log
	interruptNet  *udpRelay

	interruptWindows bool // -interrupt-windows
)

// udpRelay passes UDP to one address. The browser uses several local ports, and each gets a socket of its own.
type udpRelay struct {
	front    net.PacketConn
	to       *net.UDPAddr
	mu       sync.Mutex
	backs    map[string]net.PacketConn
	up, down atomic.Bool // dropped: page -> gateway, gateway -> page
}

func startRelay(to string) (*udpRelay, error) {
	a, err := net.ResolveUDPAddr("udp4", to)
	if err != nil {
		return nil, err
	}
	front, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &udpRelay{front: front, to: a, backs: map[string]net.PacketConn{}}
	go func() {
		b := make([]byte, 65536)
		for {
			n, from, err := front.ReadFrom(b)
			if err != nil {
				return
			}
			back, err := r.back(from)
			if err == nil && !r.up.Load() {
				_, _ = back.WriteTo(b[:n], r.to)
			}
		}
	}()
	return r, nil
}

func (r *udpRelay) back(from net.Addr) (net.PacketConn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.backs[from.String()]; c != nil {
		return c, nil
	}
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r.backs[from.String()] = c
	go func() {
		b := make([]byte, 65536)
		for {
			n, _, err := c.ReadFrom(b)
			if err != nil {
				return
			}
			if !r.down.Load() {
				_, _ = r.front.WriteTo(b[:n], from)
			}
		}
	}()
	return c, nil
}

func (r *udpRelay) port() int { return r.front.LocalAddr().(*net.UDPAddr).Port }

// relayJS leaves the page only the way through the relay, in both directions. __y2Interrupt.answer = false keeps the
// page from answering input_hold; .old = true makes the next connection that of a page which does not know it; .blind =
// true keeps the page from noticing interruptions (Chrome usually notices about when the gateway does).
func relayJS(port int) string {
	return fmt.Sprintf(`(() => {
	  const o = window.__y2Interrupt = { answer: true, old: false, blind: false };
	  const P = RTCPeerConnection.prototype, add = P.addIceCandidate;
	  P.addIceCandidate = function (c) {
	    const f = c.candidate.split(' ');
	    if (f[2].toLowerCase() !== 'udp') return Promise.resolve();
	    f[5] = '%d';
	    return add.call(this, { ...c, candidate: f.join(' ') });
	  };
	  // The answer can have the gateway's address too, if it was found by then. It also comes as a candidate of its own.
	  // Left in, Chrome goes around the relay when that stops
	  const remote = P.setRemoteDescription;
	  P.setRemoteDescription = function (d) {
	    return remote.call(this, { type: d.type, sdp: d.sdp.replace(/a=(candidate:.*|end-of-candidates)\r\n/g, '') });
	  };
	  Object.defineProperty(P, 'onicecandidate',{ set() {}, get() { return null; } });
	  Object.defineProperty(P, 'onconnectionstatechange', { set(f) {
	    this.addEventListener('connectionstatechange', (ev) => { if (!o.blind || this.connectionState !== 'disconnected') f(ev); });
	  } });
	  const D = RTCDataChannel.prototype, dsend = D.send;
	  D.send = function (d) {
	    if (!o.answer && typeof d === 'string' && d.includes('"t":"resume"')) return undefined;
	    return dsend.call(this, d);
	  };
	  const W = WebSocket.prototype, wsend = W.send;
	  W.send = function (d) {
	    const m = JSON.parse(d);
	    if (m.type === 'offer') {
	      m.sdp = m.sdp.replace(/a=candidate:.*\r\n/g, '');
	      if (o.old) delete m.input_hold;
	    }
	    return wsend.call(this, JSON.stringify(m));
	  };
	})()`, port)
}

type mockLog struct{ from int }

// since returns what the mock helper received since the last mark.
func (m *mockLog) since() string {
	b, err := os.ReadFile(interruptMock)
	if err != nil || len(b) < m.from {
		return ""
	}
	return string(b[m.from:])
}

func (m *mockLog) mark() { m.from += len(m.since()) }

func (m *mockLog) wait(ctx context.Context, re string, d time.Duration) error {
	r := regexp.MustCompile(re)
	for end := time.Now().Add(d); !r.MatchString(m.since()); time.Sleep(20 * time.Millisecond) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(end) {
			return fmt.Errorf("the helper did not get %s within %v; it got:\n%s", re, d, m.since())
		}
	}
	return nil
}

func runInterrupt(ctx context.Context, cdp *client, lines <-chan string) error {
	r := interruptNet
	mock := &mockLog{}
	js := func(expr string) error { _, err := evaluate(ctx, cdp, expr); return err }
	keyEv := func(typ, code, key string, vk int) error {
		_, err := cdp.call(ctx, "Input.dispatchKeyEvent", map[string]any{"type": typ, "key": key, "code": code,
			"windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk})
		return err
	}
	press := func(letter string) error {
		if err := js(`(document.activeElement && document.activeElement.blur(), 'ok')`); err != nil {
			return err
		}
		for _, typ := range []string{"rawKeyDown", "keyUp"} {
			if err := keyEv(typ, "Key"+strings.ToUpper(letter), letter, int(strings.ToUpper(letter)[0])); err != nil {
				return err
			}
		}
		return nil
	}
	// works checks that input reaches the helper, from the moment the relay passes everything again
	works := func(name string, back time.Time) error {
		if err := press("n"); err != nil {
			return err
		}
		if err := mock.wait(ctx, `KEY KeyN down.*\n(.*\n)*KEY KeyN up`, 5*time.Second); err != nil {
			return fmt.Errorf("[interrupted] %s: %w", name, err)
		}
		if strings.Contains(mock.since(), "KeyO") {
			return fmt.Errorf("[interrupted] %s: old input reached the helper:\n%s", name, mock.since())
		}
		fmt.Printf("  ✔ [interrupted] %s (input works %v after the network was back)\n", name, time.Since(back).Round(10*time.Millisecond))
		return nil
	}
	// interrupt stops the relay until the gateway has noticed. before runs with the connection still working (what it
	// sends makes the gateway release everything, which shows in the helper's log), during while it is interrupted
	interrupt := func(up, down bool, before, during, noticed func() error) (time.Time, error) {
		drainLines(ctx, lines, 200*time.Millisecond)
		mock.mark()
		if err := press("b"); err != nil {
			return time.Time{}, err
		}
		if before != nil {
			if err := before(); err != nil {
				return time.Time{}, err
			}
		}
		if err := mock.wait(ctx, `KEY KeyB up`, 5*time.Second); err != nil {
			return time.Time{}, err
		}
		time.Sleep(300 * time.Millisecond)
		mock.mark()
		r.up.Store(up)
		r.down.Store(down)
		defer func() { r.up.Store(false); r.down.Store(false) }()
		time.Sleep(200 * time.Millisecond)
		if err := during(); err != nil {
			return time.Time{}, err
		}
		if err := mock.wait(ctx, `release_all received`, 20*time.Second); err != nil {
			return time.Time{}, fmt.Errorf("the gateway did not notice the interruption: %w", err)
		}
		if noticed != nil {
			if err := noticed(); err != nil {
				return time.Time{}, err
			}
		}
		return time.Now(), nil
	}
	soon := func(cs []check) error { // rather than at the overall time limit
		c, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		return expect(c, lines, cs)
	}
	answered := func() error {
		return soon([]check{{"the page answered the gateway's question", regexp.MustCompile(`^SELFTEST input_hold answered id=\d+$`)}})
	}
	blind := func(on bool) error { return js(fmt.Sprintf(`(window.__y2Interrupt.blind = %v, 'ok')`, on)) }
	if interruptWindows {
		return runInterruptWindows(ctx, cdp, lines, interruption{"windows", mock, interrupt, answered, works, blind, keyEv})
	}
	const lost = "The connection was interrupted. What you typed or clicked meanwhile was not sent"

	fmt.Println("--- interruptions of the connection, through a relay")
	if err := js(toastRecorder); err != nil {
		return err
	}
	// 1. Both directions, with Shift and a mouse button held down
	x, y, err := videoPoint(ctx, cdp, 0.5, 0.5)
	if err != nil {
		return err
	}
	back, err := interrupt(true, true, func() error {
		if err := keyEv("rawKeyDown", "ShiftLeft", "Shift", 16); err != nil {
			return err
		}
		if err := mouseAt(ctx, cdp, "mousePressed", x, y, 1); err != nil {
			return err
		}
		return mock.wait(ctx, `BUTTON .*buttons=[^\n]*(?i:left)`, 5*time.Second)
	}, func() error { return press("o") }, func() error {
		// The pauses between two retransmissions have grown by then. Chrome gives up after about 15 seconds in all, and
		// the page starts a new connection
		time.Sleep(4 * time.Second)
		return nil
	})
	if err != nil {
		return err
	}
	if err := answered(); err != nil {
		return err
	}
	if err := waitToast(ctx, cdp, "[interrupted] the page says that input was dropped", lost); err != nil {
		return err
	}
	if err := errors.Join(mouseAt(ctx, cdp, "mouseReleased", x, y, 0), keyEv("keyUp", "ShiftLeft", "Shift", 16)); err != nil {
		return err
	}
	if err := works("both directions: Shift and the button were released, and old keys did not arrive", back); err != nil {
		return err
	}
	if !regexp.MustCompile(`KEY KeyN down mods=\[\]`).MatchString(mock.since()) {
		return fmt.Errorf("[interrupted] a modifier is still on:\n%s", mock.since())
	}

	// 2. Only the gateway notices, during a Japanese composition: text committed meanwhile is old, and what is still
	// being composed arrives once it is committed
	if err := blind(true); err != nil {
		return err
	}
	back, err = interrupt(true, false, nil, func() error {
		if err := clickVideo(ctx, cdp, 0.5, 0.5); err != nil {
			return err
		}
		if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "古い"}); err != nil {
			return err
		}
		_, err := cdp.call(ctx, "Input.imeSetComposition", map[string]any{"text": "にほんご", "selectionStart": 4, "selectionEnd": 4})
		return err
	}, nil)
	if err != nil {
		return err
	}
	if err := answered(); err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Input.insertText", map[string]any{"text": "日本語"}); err != nil {
		return err
	}
	if err := mock.wait(ctx, `TEXT #\d+ "日本語"`, 5*time.Second); err != nil {
		return err
	}
	if s := mock.since(); strings.Contains(s, "古い") || strings.Count(s, "日本語") != 1 {
		return fmt.Errorf("[interrupted] composition: the helper got:\n%s", s)
	}
	if err := works("only the gateway noticed: committed text was dropped, and the open composition arrived once", back); err != nil {
		return err
	}

	// 3. A paste: the content may arrive, the paste key may not. First the page notices the interruption, then it does
	// not, and the content is still being sent when the gateway asks (900 KiB at 256 KiB/s)
	what, err := uiText("en", "text")
	if err != nil {
		return err
	}
	noKey, err := uiFormat("en", `Sent to the host's clipboard ({what}), but not pasted, because the connection was interrupted. Paste it on the host.`, map[string]string{"what": what})
	if err != nil {
		return err
	}
	for _, c := range []struct {
		blind bool
		name  string
		size  int
	}{
		{false, "a paste", 10},
		{true, "a long paste, going on when the connection is back, when only the gateway noticed", 900 << 10},
	} {
		if err := errors.Join(blind(c.blind), js(`(window.__y2Toasts.length = 0, 'ok')`)); err != nil {
			return err
		}
		var noticed func() error
		if !c.blind { // a paste this short is done before a page that notices late
			noticed = func() error {
				return soon([]check{{"the page noticed the interruption, too", regexp.MustCompile(`^SELFTEST state=disconnected$`)}})
			}
		}
		back, err = interrupt(true, false, nil, func() error { return js(pasteTextJS(strings.Repeat("p", c.size))) }, noticed)
		if err != nil {
			return err
		}
		if err := answered(); err != nil {
			return err
		}
		if err := waitToast(ctx, cdp, "[interrupted] "+c.name+": the page says so", noKey); err != nil {
			return err
		}
		if err := works(c.name+": its key did not arrive", back); err != nil {
			return err
		}
		if strings.Contains(mock.since(), "KeyV") {
			return fmt.Errorf("[interrupted] the paste key reached the helper:\n%s", mock.since())
		}
	}

	// 4. A password being sent as keystrokes while the connection comes back: no part of it arrives
	back, err = interrupt(true, false, nil, func() error { return nil }, func() error {
		if err := js(`(() => { const i = document.getElementById('kf-input'); i.value = 'o'.repeat(128);
		  i.form.requestSubmit(); return 'ok'; })()`); err != nil {
			return err
		}
		time.Sleep(700 * time.Millisecond)
		return nil
	})
	if err != nil {
		return err
	}
	if err := soon([]check{
		{"the page answered the gateway's question", regexp.MustCompile(`^SELFTEST input_hold answered id=\d+$`)},
		{"[interrupted] sending the password stopped", regexp.MustCompile(`^SELFTEST keyfield bad$`)},
	}); err != nil {
		return err
	}
	if err := works("a password being sent: no part of it arrived", back); err != nil {
		return err
	}

	if err := runInterruptTouch(ctx, cdp, lines, interruption{"linux", mock, interrupt, answered, works, blind, keyEv}); err != nil {
		return err
	}

	// 5. The page does not answer: the gateway closes the connection, and the page connects again by itself
	if err := js(`(window.__y2Interrupt.blind = false, window.__y2Interrupt.answer = false,window.__y2Interrupt.old = true, 'ok')`); err != nil {
		return err
	}
	back, err = interrupt(true, false, nil, func() error { return press("o") }, nil)
	if err != nil {
		return err
	}
	if err := soon([]check{
		{"[interrupted] without an answer, the page connects again", regexp.MustCompile(`^SELFTEST state=connecting$`)},
		{"[interrupted] and is connected", regexp.MustCompile(`^SELFTEST state=connected$`)},
		{"[interrupted] with its input channel", regexp.MustCompile(`^SELFTEST channel open input$`)},
	}); err != nil {
		return err
	}
	if err := works("no answer: a new connection", back); err != nil {
		return err
	}

	// 6. That connection is one of an older page. It keeps the behaviour it had: old input arrives, nothing is held.
	// Only the gateway notices: a page that does, sends nothing until it is connected again, and the key would be lost
	if err := blind(true); err != nil {
		return err
	}
	back, err = interrupt(true, false, nil, func() error { return press("o") }, nil)
	if err != nil {
		return err
	}
	if err := press("n"); err != nil {
		return err
	}
	if err := mock.wait(ctx, `KEY KeyO down.*\n(.*\n)*KEY KeyN up`, 15*time.Second); err != nil {
		return fmt.Errorf("[interrupted] a page of an older version: %w", err)
	}
	fmt.Printf("  ✔ [interrupted] a page of an older version: its input is not held (works %v after the network was back)\n", time.Since(back).Round(10*time.Millisecond))
	return nil
}
