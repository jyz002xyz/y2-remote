package main

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Phrases and learning of the Japanese input (J3, added 2026-12-23; web/romaji.js, POST /api/conv with "s"). Checked
// in the notebook layout: with ここではきものをぬぐ the arrows put the end of the first phrase after ここで and after
// ここでは (the strip shows it as |), and the candidates are for that much; Enter sends it and the rest stays; the up and
// down arrows select candidates; none of the arrows reach the host while there is a reading, and they do without one;
// another key sends the whole reading before it, not only the first phrase; the 12-key layout's arrows do the same.
// Learning: off by default and then nothing is stored; on, a chosen text comes first the next time; "Forget learned
// words" removes it.
func notebookPhrase(ctx context.Context, cdp *client, lines <-chan string) error {
	drainLines(ctx, lines, 200*time.Millisecond)
	tap := func(ids ...string) error {
		for _, id := range ids {
			if err := tapPadKey(ctx, cdp, id); err != nil {
				return err
			}
		}
		return nil
	}
	// toSplit moves the end of the first phrase to n characters with the arrows (left, right: their key ids)
	toSplit := func(name, left, right string, n int, first, view string) error {
		s, err := waitJa(ctx, cdp, name+": the candidates came", func(s jaState) bool { return s.Fresh && s.Auto > 0 })
		if err != nil {
			return err
		}
		at := s.Split
		if at == 0 {
			at = s.Auto
		}
		if at == n { // one step away and back, so that the arrows are used
			step := []string{left, right}
			if n == 1 {
				step = []string{right, left}
			}
			if err := tap(step...); err != nil {
				return err
			}
		}
		for ; at > n; at-- {
			if err := tap(left); err != nil {
				return err
			}
		}
		for ; at < n; at++ {
			if err := tap(right); err != nil {
				return err
			}
		}
		_, err = waitJa(ctx, cdp, fmt.Sprintf("%s: the first phrase ends after %d characters, %s first", name, n, first), func(s jaState) bool {
			return s.Fresh && s.Split == n && len(s.Cands) > 1 && s.Cands[0] == first && s.ReadText == view && !s.Scrolled
		})
		return err
	}

	if err := tap("ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[phrase] the Japanese input is on", regexp.MustCompile(`^SELFTEST ja on=true stop=none$`)}}); err != nil {
		return err
	}
	s, err := jaStateNow(ctx, cdp)
	if err != nil {
		return err
	}
	if s.StoredPairs != "" || s.Pairs != 0 {
		return fmt.Errorf("[phrase] %d pairs learned (stored %v) with learning off", s.Pairs, s.StoredPairs != "")
	}
	fmt.Println("  ✔ [phrase] learning is off by default: nothing was stored by the checks before")

	// 1. The end of the first phrase
	if err := typePad(ctx, cdp, "kokodehakimonowonugu"); err != nil {
		return err
	}
	if err := toSplit("[phrase]", "k-ArrowLeft", "k-ArrowRight", 3, "ここで", "ここで|はきものをぬぐ"); err != nil {
		return err
	}
	if err := toSplit("[phrase]", "k-ArrowLeft", "k-ArrowRight", 4, "ここでは", "ここでは|きものをぬぐ"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[phrase] the arrows sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}
	if err := tap("k-Enter"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[phrase] Enter sent the first phrase", textEcho("ここでは")}}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the rest stays to convert", func(s jaState) bool {
		return s.Fresh && s.Reading == "きものをぬぐ" && s.Split == 0
	}); err != nil {
		return err
	}

	// 2. Up and down; Esc
	n := 0
	for _, k := range []struct {
		id   string
		want func(sel, n int) bool
		name string
	}{
		{"k-ArrowDown", func(sel, _ int) bool { return sel == 1 }, "the down arrow selected the next candidate"},
		{"k-ArrowUp", func(sel, _ int) bool { return sel == 0 }, "the up arrow selected the one before"},
		{"k-ArrowUp", func(sel, n int) bool { return sel == n-1 }, "before the first is the last"},
	} {
		if err := tap(k.id); err != nil {
			return err
		}
		if _, err := waitJa(ctx, cdp, "[phrase] "+k.name, func(s jaState) bool { n = len(s.Cands); return n > 1 && k.want(s.Sel, n) }); err != nil {
			return err
		}
	}
	if err := tap("k-Escape"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[phrase] the up and down arrows and Esc sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}

	// 3. Another key sends the whole reading first, not only the phrase; then the key
	if err := typePad(ctx, cdp, "nihongo"); err != nil {
		return err
	}
	if err := toSplit("[phrase]", "k-ArrowLeft", "k-ArrowRight", 3, "日本", "にほん|ご"); err != nil {
		return err
	}
	if err := tap("k-Tab"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[phrase] Tab: the phrase went with the rest after it", regexp.MustCompile(`^SELFTEST echo TEXT #\d+ "日本[^"]+"`)},
		{"[phrase] then the Tab key", keyEcho("Tab", "down", "")},
	}); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] nothing is left to convert", func(s jaState) bool { return s.ReadingLen == 0 }); err != nil {
		return err
	}

	// 4. Without a reading the arrows are keys
	drainLines(ctx, lines, 200*time.Millisecond)
	for _, code := range []string{"ArrowLeft", "ArrowUp"} {
		if err := tap("k-" + code); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[phrase] without a reading " + code + " goes to the host", keyEcho(code, "down", "")}}); err != nil {
			return err
		}
	}

	// 5. The 12-key layout's arrows
	if err := tap("layout"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the 12 keys", func(s jaState) bool { return s.Mode == "flick" }); err != nil {
		return err
	}
	drainLines(ctx, lines, 200*time.Millisecond)
	for _, k := range [][2]string{{"f-na", "l"}, {"f-ha", "d"}, {"f-wa", "u"}, {"f-ka", "d"}} {
		if err := flickPadKey(ctx, cdp, k[0], k[1], nil); err != nil {
			return err
		}
	}
	if err := tap("f-mod"); err != nil {
		return err
	}
	if err := toSplit("[phrase] 12 keys", "f-ArrowLeft", "f-ArrowRight", 3, "日本", "にほん|ご"); err != nil {
		return err
	}
	if err := tap("f-Escape"); err != nil {
		return err
	}
	if err := expectNone(ctx, lines, "[phrase] 12 keys: the arrows sent nothing", anyEcho, 300*time.Millisecond); err != nil {
		return err
	}
	if err := tap("layout"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the QWERTY keys again", func(s jaState) bool { return s.Mode == "qwerty-ja" && s.ReadingLen == 0 }); err != nil {
		return err
	}

	// 6. Learning (JaSecret: selftest-chrome.sh checks that it reached no log and no diagnostics)
	click := func(id string) error {
		_, err := evaluate(ctx, cdp, `document.getElementById('`+id+`').click(), 'ok'`)
		return err
	}
	if err := click("sug-learn"); err != nil {
		return err
	}
	if err := typePad(ctx, cdp, JaSecret); err != nil {
		return err
	}
	s, err = waitJa(ctx, cdp, "[phrase] learning on: a reading", func(s jaState) bool { return s.Fresh && s.Reading == JaSecretKana && len(s.Cands) > 1 })
	if err != nil {
		return err
	}
	first, second := s.Cands[0], s.Cands[1]
	if err := tap("k-ArrowDown", "k-Enter"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the chosen text was learned on this device", func(s jaState) bool {
		return s.Pairs == 1 && strings.Contains(s.StoredPairs, second)
	}); err != nil {
		return err
	}
	if err := typePad(ctx, cdp, JaSecret); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the learned text comes first now", func(s jaState) bool {
		return s.Fresh && s.Reading == JaSecretKana && len(s.Cands) > 1 && s.Cands[0] == second && s.Cands[1] == first
	}); err != nil {
		return err
	}
	if err := tap("k-Escape"); err != nil {
		return err
	}
	if err := click("sug-forget"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, `[phrase] "Forget learned words" removed it`, func(s jaState) bool { return s.Pairs == 0 && s.StoredPairs == "" }); err != nil {
		return err
	}
	if err := typePad(ctx, cdp, JaSecret); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] the order is the gateway's again", func(s jaState) bool {
		return s.Fresh && s.Reading == JaSecretKana && len(s.Cands) > 1 && s.Cands[0] == first
	}); err != nil {
		return err
	}
	if err := click("sug-learn"); err != nil { // off again
		return err
	}
	if err := tap("k-Enter"); err != nil {
		return err
	}
	if _, err := waitJa(ctx, cdp, "[phrase] learning off: the text sent was not stored", func(s jaState) bool {
		return s.ReadingLen == 0 && s.Pairs == 0 && s.StoredPairs == ""
	}); err != nil {
		return err
	}
	if err := tap("ja"); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[phrase] the Japanese input is off", regexp.MustCompile(`^SELFTEST ja on=false `)}}); err != nil {
		return err
	}
	drainLines(ctx, lines, 300*time.Millisecond)
	return nil
}
