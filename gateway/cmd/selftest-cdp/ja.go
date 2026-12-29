package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"
)

// Japanese input of the own keyboard (J1, added 2026-12-22; web/romaji.js, POST /api/conv). Checked in the notebook
// layout with the dictionary of web/dict: the あ key turns it on; "nihongo" composes a reading and the gateway's
// candidates come, "日本語" first; Enter sends it as TEXT (and nothing before that: no key reaches the mock); Space
// selects the next candidate and Enter sends that one; Backspace takes back one character of the reading and Esc
// drops it without sending anything; a password field on the host and the key-input field drop the reading and stop
// the input (the strip is the word suggestions' again); the page does not scroll with the reading shown; turned off,
// the letters go as keys again. JaSecret is typed as a reading only: selftest-chrome.sh checks that neither it nor
// its kana is in the gateway log, the audit log or the diagnostics.

// JaSecret is a reading typed during the check (romaji, and its kana in JaSecretKana).
const (
	JaSecret     = "kisyadann"
	JaSecretKana = "きしゃだん"
)

type jaState struct {
	On, Available bool
	Stop          string
	ReadingLen    int
	Fresh         bool
	Cands         []string
	Sel           int
	Shown         []string
	ReadShown     bool
	EnShown       bool
	Scrolled      bool
	// the 12-key layout (J2; flick.go)
	Reading            string
	Mode               string
	FlickRows          int
	KbdH, KbdBottom    float64
	InnerH             float64
	KanaKeys           int
	KanaMinW, KanaMinH float64
	Guide              string
	// phrases and learning (J3; phrase.go)
	Split, Auto int
	ReadText    string
	Pairs       int
	StoredPairs string
}

func jaStateNow(ctx context.Context, cdp *client) (jaState, error) {
	var s jaState
	v, err := evaluate(ctx, cdp, `window.__y2SelftestJa()`)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return s, fmt.Errorf("cannot read the Japanese input state: %s", v)
	}
	return s, nil
}

// waitJa waits until the state passes ok (the candidates come from the gateway: the first conversion loads the
// dictionary, which takes up to a few seconds)
func waitJa(ctx context.Context, cdp *client, name string, ok func(jaState) bool) (jaState, error) {
	var s jaState
	var err error
	for i := 0; i < 200; i++ {
		if s, err = jaStateNow(ctx, cdp); err != nil {
			return s, err
		}
		if ok(s) {
			fmt.Printf("  ✔ %s (reading %d characters, candidates %v)\n", name, s.ReadingLen, head(s.Cands, 5))
			return s, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return s, fmt.Errorf("%s: on %v, stop %q, reading %d characters, candidates %v (number %d selected, fresh %v)", name, s.On, s.Stop, s.ReadingLen, s.Cands, s.Sel, s.Fresh)
}

func head(a []string, n int) []string {
	if len(a) > n {
		return a[:n]
	}
	return a
}

var anyEcho = regexp.MustCompile(`^SELFTEST echo (TEXT|KEY) `)

func textEcho(text string) *regexp.Regexp {
	return regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "` + regexp.QuoteMeta(text) + `"`)
}

func notebookJa(ctx context.Context, cdp *client, lines <-chan string) error {
	drainLines(ctx, lines, 200*time.Millisecond)
	// 1. Off by default; the gateway offers the conversion; the あ key turns it on
	s, err := jaStateNow(ctx, cdp)
	if err != nil {
		return err
	}
	if s.On || !s.Available {
		return fmt.Errorf("[ja] on %v (want off by default), offered by the gateway %v", s.On, s.Available)
	}
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[ja] the あ key turned the Japanese input on", regexp.MustCompile(`^SELFTEST ja on=true stop=none$`)}}); err != nil {
		return err
	}

	// 2. "nihongo": candidates with 日本語 first, the reading on the strip, nothing sent; Enter sends 日本語 as TEXT
	if err := typePad(ctx, cdp, "nihongo"); err != nil {
		return err
	}
	s, err = waitJa(ctx, cdp, `[ja] "nihongo": the candidates came, 日本語 first`, func(s jaState) bool {
		return s.Fresh && s.ReadingLen == 4 && len(s.Cands) > 1 && s.Cands[0] == "日本語"
	})
	if err != nil {
		return err
	}
	if !s.ReadShown || s.EnShown || s.Shown[0] != "日本語" {
		return fmt.Errorf("[ja] the strip shows reading %v, EN %v, words %v", s.ReadShown, s.EnShown, s.Shown)
	}
	if s.Scrolled {
		return fmt.Errorf("[ja] the page scrolled with the reading shown")
	}
	fmt.Println("  ✔ [ja] the strip shows the reading and the candidates instead of EN, and the page does not scroll")
	if err := expectNone(ctx, lines, "[ja] nothing was sent while composing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-Enter"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[ja] Enter sent 日本語 as TEXT", textEcho("日本語")}}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[ja] after Enter the reading is empty", func(s jaState) bool { return s.ReadingLen == 0 && !s.ReadShown }); err != nil {
		return err
	}

	// 3. Space selects the next candidate; Enter sends that one
	if err := typePad(ctx, cdp, JaSecret); err != nil {
		return err
	}
	s, err = waitJa(ctx, cdp, "[ja] another reading: two or more candidates", func(s jaState) bool { return s.Fresh && len(s.Cands) > 1 })
	if err != nil {
		return err
	}
	second := s.Cands[1]
	if err := tapPadKey(ctx, cdp, "k-Space"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[ja] Space selected the second candidate", func(s jaState) bool { return s.Sel == 1 }); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[ja] Space sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-Enter"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[ja] Enter sent the selected candidate", textEcho(second)}}); err != nil {
		return err
	}

	// 4. Backspace takes back one character; Esc drops the reading and nothing is sent
	if err := typePad(ctx, cdp, "nihongoa"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, `[ja] "nihongoa": 5 characters`, func(s jaState) bool { return s.ReadingLen == 5 }); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-Backspace"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[ja] Backspace took back one character: 日本語 first again", func(s jaState) bool {
		return s.ReadingLen == 4 && s.Fresh && len(s.Cands) > 0 && s.Cands[0] == "日本語"
	}); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-Escape"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[ja] Esc dropped the reading", func(s jaState) bool { return s.ReadingLen == 0 }); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[ja] Backspace and Esc sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}

	// 5. Stop conditions: the reading is dropped without sending anything, the strip is the suggestions' again
	js := func(expr string) func() error {
		return func() error { _, err := evaluate(ctx, cdp, expr); return err }
	}
	cases := []struct {
		name, want string
		on, off    func() error
	}{
		{"a password field on the host", "scene", js(`window.__y2SelftestControl({type: 'input_scene', scene: 'password'}), 'ok'`),
			js(`window.__y2SelftestControl({type: 'input_scene', scene: 'normal'}), 'ok'`)},
		{"the key-input field focused", "keyfield", func() error {
			if err := openHudTab(ctx, cdp, "input"); err != nil {
				return err
			}
			return js(`document.getElementById('kf-input').focus(), 'ok'`)()
		}, func() error {
			if err := js(`document.activeElement.blur(), 'ok'`)(); err != nil {
				return err
			}
			return setDetails(ctx, cdp, lines, false)
		}},
	}
	for _, c := range cases {
		if err := typePad(ctx, cdp, JaSecret); err != nil {
			return err
		}
		if _, err := waitJa(ctx, cdp, "[ja] composing before: "+c.name, func(s jaState) bool { return s.ReadingLen > 0 && s.Stop == "" }); err != nil {
			return err
		}
		if err := c.on(); err != nil {
			return err
		}
		if _, err := waitJa(ctx, cdp, "[ja] stopped and the reading dropped: "+c.name, func(s jaState) bool {
			return s.Stop == c.want && s.ReadingLen == 0 && !s.ReadShown && s.EnShown
		}); err != nil {
			return err
		}
		if err := c.off(); err != nil {
			return err
		}
		if _, err := waitJa(ctx, cdp, "[ja] usable again after: "+c.name, func(s jaState) bool { return s.Stop == "" }); err != nil {
			return err
		}
		if err := expectNone(ctx, lines, "[ja] nothing was sent: "+c.name, regexp.MustCompile(`^SELFTEST echo TEXT `), 300*time.Millisecond); err != nil {
			return err
		}
	}

	// 6. Off again: letters go as keys
	drainLines(ctx, lines, 200*time.Millisecond)
	if err := tapPadKey(ctx, cdp, "ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[ja] the あ key turned it off", regexp.MustCompile(`^SELFTEST ja on=false `)}}); err != nil {
		return err
	}
	if err := tapPadKey(ctx, cdp, "k-KeyA"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[ja] off: the A key reached the mock as a key", keyEcho("KeyA", "down", "")}}); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
