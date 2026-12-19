package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Clipboard sharing and secure input UI checks (added 2026-12-19; docs/CLIPBOARD.md, docs/SECURE-INPUT.md).
//
// -clipboard (with the mock helper, which keeps what it receives as its host clipboard and announces it back):
//   - text, an image (a JPEG converted to PNG by the client) and two files go to the host through a synthetic paste
//     event and the file picker; text and images are followed by the paste key (Ctrl+V), files are not
//   - what comes back is copied to the browser's clipboard automatically (text, image) or downloaded after a tap on
//     "Download" (files, into a temporary directory), and the contents are compared
//   - the device restriction turns a kind off (the client refuses, and the gateway rejects a forged offer)
//   - the notifications are shown in English and, after switching the HUD language, in Japanese
//   - the secure input scene indicator, the refusal notice and the capture_closed notice (control messages delivered
//     on the page with __y2SelftestControl, since the mock does not produce them)
//
// -clipboard-server "to_host=K,... to_client=K,..." (a gateway started with a restricted server policy): the kinds the
// server disabled are shown as "disabled by the server" and cannot be turned on, and the gateway rejects them even
// when the device claims to allow them.
//
// Contents and file names are test data with fixed markers, so the script can check that they reach no log.

var (
	checkClipboard bool
	clipServer     string // -clipboard-server
)

// Test data: the markers are searched for in the gateway log and the audit log by scripts/selftest-chrome.sh
const (
	clipText      = "y2clipTEXTmarker \u30af\u30ea\u30c3\u30d7\u30dc\u30fc\u30c9 <b>&amp;</b>"
	clipFileName1 = "y2clipFILEmarker-report.txt"
	clipFileName2 = "y2clipFILEmarker-\u65e5\u672c\u8a9e.csv"
	clipFileData1 = "first file\n"
	clipFileData2 = "a,b\n1,2\n"
)

// waitJS polls expr on the page until it returns want (or d passes).
func waitJS(ctx context.Context, cdp *client, expr, want string, d time.Duration) (string, error) {
	end := time.Now().Add(d)
	var v string
	var err error
	for {
		v, err = evaluate(ctx, cdp, expr)
		if err == nil && v == want {
			return v, nil
		}
		if time.Now().After(end) {
			if err != nil {
				return v, err
			}
			return v, fmt.Errorf("%s: got %q, want %q", expr, v, want)
		}
		select {
		case <-ctx.Done():
			return v, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// uiFormat returns the text of key in lang with the placeholders filled in.
func uiFormat(lang, key string, vars map[string]string) (string, error) {
	s, err := uiText(lang, key)
	if err != nil {
		return "", err
	}
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s, nil
}

// expectWithout is expect that fails when a line matches bad.
func expectWithout(ctx context.Context, lines <-chan string, cs []check, bad *regexp.Regexp, badName string) error {
	done := make([]bool, len(cs))
	remaining := len(cs)
	for remaining > 0 {
		select {
		case <-ctx.Done():
			var missing []string
			for i, ok := range done {
				if !ok {
					missing = append(missing, cs[i].name)
				}
			}
			return fmt.Errorf("not confirmed in time: %s", strings.Join(missing, "; "))
		case l := <-lines:
			fmt.Println(l)
			if bad.MatchString(l) {
				return fmt.Errorf("%s: %s", badName, l)
			}
			for i, c := range cs {
				if !done[i] && c.re.MatchString(l) {
					done[i] = true
					remaining--
					fmt.Printf("  ✔ %s\n", c.name)
				}
			}
		}
	}
	return nil
}

// toastRecorder keeps every text the notice element shows (notices can replace each other quickly).
const toastRecorder = `(() => { window.__y2Toasts = []; const t = document.getElementById('toast');
  new MutationObserver(() => window.__y2Toasts.push(t.textContent)).observe(t, {childList: true, characterData: true, subtree: true});
  return 'ok'; })()`

// waitToast waits until a notice with exactly text was shown.
func waitToast(ctx context.Context, cdp *client, name, text string) error {
	expr := fmt.Sprintf(`String((window.__y2Toasts || []).includes(%q))`, text)
	if _, err := waitJS(ctx, cdp, expr, "true", 10*time.Second); err != nil {
		all, _ := evaluate(ctx, cdp, `JSON.stringify(window.__y2Toasts || [])`)
		return fmt.Errorf("%s: the notice %q was not shown (shown: %s)", name, text, all)
	}
	fmt.Printf("  ✔ %s (%q)\n", name, text)
	return nil
}

func pasteTextJS(text string) string {
	return fmt.Sprintf(`(() => { const dt = new DataTransfer(); dt.setData('text/plain', %q);
	  document.getElementById('sink').dispatchEvent(new ClipboardEvent('paste', {clipboardData: dt, bubbles: true, cancelable: true}));
	  return 'ok'; })()`, text)
}

// pasteJPEG pastes a small picture as JPEG (the client converts it to PNG).
const pasteJPEG = `(async () => { const c = document.createElement('canvas'); c.width = 40; c.height = 30;
  const g = c.getContext('2d'); g.fillStyle = '#c33'; g.fillRect(0, 0, 40, 30); g.fillStyle = '#3c3'; g.fillRect(10, 10, 20, 10);
  const b = await new Promise((r) => c.toBlob(r, 'image/jpeg'));
  const dt = new DataTransfer(); dt.items.add(new File([b], 'photo.jpg', {type: 'image/jpeg'}));
  document.getElementById('sink').dispatchEvent(new ClipboardEvent('paste', {clipboardData: dt, bubbles: true, cancelable: true}));
  return 'ok'; })()`

func chooseFilesJS() string {
	return fmt.Sprintf(`(() => { const dt = new DataTransfer();
	  dt.items.add(new File([%q], %q, {type: 'text/plain'})); dt.items.add(new File([%q], %q, {type: 'text/csv'}));
	  const i = document.getElementById('clip-file-input'); i.files = dt.files; i.dispatchEvent(new Event('change'));
	  return 'ok'; })()`, clipFileData1, clipFileName1, clipFileData2, clipFileName2)
}

func deviceBoxJS(dir, kind, prop string) string {
	return fmt.Sprintf(`(() => { const b = document.querySelector('#clip-device input[data-dir=%s][data-kind=%s]'); return String(%s); })()`, dir, kind, prop)
}

// clipReachJS opens Details and reports, for the clipboard's device checkboxes, whether they were cut off by the
// scrolling box (the HUD or the floating Details), whether that box showed the "more below" hint, and whether each
// checkbox is the element under its center after scrolling it into view.
const clipReachJS = `new Promise((res) => {
  const d = document.getElementById('hud-details'), hud = document.getElementById('hud');
  const wasHidden = d.hidden;
  if (wasHidden) document.getElementById('hud-more').click();
  setTimeout(() => {
    const boxes = [...document.querySelectorAll('#clip-device input')];
    const last = boxes[boxes.length - 1].getBoundingClientRect();
    const sc = hud.classList.contains('details-float') ? d : hud;
    sc.scrollTop = 0;
    setTimeout(() => {
      const edge = sc.getBoundingClientRect().bottom;
      const cut = last.bottom > Math.min(edge, innerHeight);
      const hint = sc.classList.contains('more-below');
      const miss = boxes.filter((b) => { b.scrollIntoView({block: 'nearest'}); const q = b.getBoundingClientRect();
        return document.elementFromPoint(q.left + q.width / 2, q.top + q.height / 2) !== b; })
        .map((b) => b.dataset.dir + '.' + b.dataset.kind);
      const hintAtEnd = (sc.scrollTop = sc.scrollHeight, sc.dispatchEvent(new Event('scroll')), sc.classList.contains('more-below'));
      sc.scrollTop = 0;
      if (wasHidden) document.getElementById('hud-more').click();
      res(JSON.stringify({cut, hint, hintAtEnd, miss, boxes: boxes.length}));
    }, 300);
  }, 400); })`

// checkClipRowsReachable checks that the clipboard's per-device switches ("To host", "To this device") can be
// reached at desktop and phone sizes, including a phone held sideways where Details float and scroll (seen on a real
// device 2026-12-20: the "To this device" row was below the edge and nothing showed that the panel scrolls).
func checkClipRowsReachable(ctx context.Context, cdp *client) error {
	type size struct {
		w, h   int
		mobile bool
	}
	sizes := []size{{1280, 800, false}, {390, 664, true}, {667, 300, true}}
	defer func() {
		_, _ = cdp.call(ctx, "Emulation.clearDeviceMetricsOverride", map[string]any{})
	}()
	sawCut := false
	for _, s := range sizes {
		if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": s.w, "height": s.h, "deviceScaleFactor": 1, "mobile": s.mobile}); err != nil {
			return fmt.Errorf("Emulation.setDeviceMetricsOverride: %w", err)
		}
		v, err := evaluateAwait(ctx, cdp, clipReachJS)
		if err != nil {
			return err
		}
		var r struct {
			Cut, Hint, HintAtEnd bool
			Miss                 []string
			Boxes                int
		}
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return fmt.Errorf("[clipboard] reach check: %q: %w", v, err)
		}
		where := fmt.Sprintf("%dx%d", s.w, s.h)
		if r.Boxes != 6 || len(r.Miss) > 0 {
			return fmt.Errorf("[clipboard] %s: the device switches cannot all be reached in Details (%d boxes, not reachable: %v)", where, r.Boxes, r.Miss)
		}
		if r.Cut && !r.Hint {
			return fmt.Errorf("[clipboard] %s: the device switches are below the edge but the \"more below\" hint is not shown", where)
		}
		if r.HintAtEnd {
			return fmt.Errorf("[clipboard] %s: the \"more below\" hint stays after scrolling to the end", where)
		}
		sawCut = sawCut || r.Cut
		fmt.Printf("  ✔ [clipboard] %s: \"To host\" and \"To this device\" can be reached in Details%s\n", where,
			map[bool]string{true: " (below the edge at first, with the \"more below\" hint)", false: ""}[r.Cut])
	}
	if !sawCut {
		return fmt.Errorf("[clipboard] none of the sizes put the device switches below the edge (the check of the hint did not run)")
	}
	return nil
}

func runClipboard(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- clipboard sharing (to the host and back, downloads, device restriction, notices in English and Japanese)")
	lang, err := pageLang(ctx, cdp)
	if err != nil {
		return err
	}
	if _, err := waitJS(ctx, cdp, `String(!document.getElementById('clip-row').hidden)`, "true", 10*time.Second); err != nil {
		return fmt.Errorf("[clipboard] the clipboard row is not shown (no clip_policy received?): %w", err)
	}
	fmt.Println("  ✔ [clipboard] the server policy arrived (the HUD shows the clipboard row)")
	if err := checkClipRowsReachable(ctx, cdp); err != nil {
		return err
	}
	// Fail at once when the gateway allows nothing (e.g. a helper without the clipboard capability)
	if v, err := evaluate(ctx, cdp, `String(document.querySelectorAll('#clip-device input:not([disabled])').length)`); err != nil || v != "6" {
		return fmt.Errorf("[clipboard] the server policy does not allow every kind in both directions (%s of 6 enabled; does the helper declare the clipboard capability?) %v", v, err)
	}
	origin, err := evaluate(ctx, cdp, `location.origin`)
	if err != nil {
		return err
	}
	if _, err := cdp.call(ctx, "Browser.grantPermissions", map[string]any{"origin": origin,
		"permissions": []string{"clipboardReadWrite", "clipboardSanitizedWrite"}}); err != nil {
		return fmt.Errorf("Browser.grantPermissions: %w", err)
	}
	if _, err := cdp.call(ctx, "Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}); err != nil {
		return fmt.Errorf("Emulation.setFocusEmulationEnabled: %w", err)
	}
	if v, err := evaluate(ctx, cdp, `String(window.__y2SelftestClipAuto())`); err != nil || v != "true" {
		return fmt.Errorf("[clipboard] Chrome should copy automatically (got %q, %v)", v, err)
	}
	if _, err := evaluate(ctx, cdp, toastRecorder); err != nil {
		return err
	}

	// 1. Text: paste -> host -> paste key -> announced back -> copied automatically
	if _, err := evaluate(ctx, cdp, pasteTextJS(clipText)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[clipboard] text was offered and sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard] the paste key followed", regexp.MustCompile(`^SELFTEST clip paste key sent$`)},
		{"[clipboard] the paste key reached the mock (Ctrl+V)", regexp.MustCompile(`^SELFTEST echo KEY KeyV down mods=\[ctrl\]`)},
		{"[clipboard] the host announced the text back", regexp.MustCompile(`^SELFTEST clip available kind=text items=1 secret=false$`)},
		{"[clipboard] the text was fetched and copied automatically", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}); err != nil {
		return err
	}
	if got, err := evaluateAwait(ctx, cdp, `navigator.clipboard.readText()`); err != nil {
		return err
	} else if got != clipText {
		return fmt.Errorf("[clipboard] the browser clipboard does not hold the text that went round (%d characters instead of %d)", len([]rune(got)), len([]rune(clipText)))
	}
	fmt.Println("  ✔ [clipboard] the browser clipboard holds exactly the text that went to the host and back")
	for _, n := range []struct{ name, key string }{
		{"[clipboard] notice: sent to the host", "Sent to host: {what}"},
		{"[clipboard] notice: copied from the host", "Copied from host: {what}"},
	} {
		what, err := uiText(lang, "text")
		if err != nil {
			return err
		}
		s, err := uiFormat(lang, n.key, map[string]string{"what": what})
		if err != nil {
			return err
		}
		if err := waitToast(ctx, cdp, n.name, s); err != nil {
			return err
		}
	}

	// 2. An image (JPEG, converted to PNG)
	if _, err := evaluateAwait(ctx, cdp, pasteJPEG); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{
		{"[clipboard] the image was sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=image$`)},
		{"[clipboard] the host announced the image back", regexp.MustCompile(`^SELFTEST clip available kind=image items=1 secret=false$`)},
		{"[clipboard] the image was fetched and copied automatically", regexp.MustCompile(`^SELFTEST clip received kind=image items=1$`)},
	}); err != nil {
		return err
	}
	if got, err := evaluateAwait(ctx, cdp, `(async () => { const it = await navigator.clipboard.read();
	  const b = await it[0].getType('image/png'); const u = new Uint8Array(await b.arrayBuffer());
	  return it[0].types.join(',') + ' png=' + (u[0] === 0x89 && u[1] === 0x50 && u[2] === 0x4e && u[3] === 0x47); })()`); err != nil {
		return err
	} else if !strings.Contains(got, "image/png") || !strings.HasSuffix(got, "png=true") {
		return fmt.Errorf("[clipboard] the browser clipboard does not hold a PNG image: %s", got)
	}
	fmt.Println("  ✔ [clipboard] the browser clipboard holds a PNG image (converted from JPEG on the way to the host)")
	if s, err := uiFormatNested(lang, "Copied from host: {what}", "what", "image (PNG)"); err != nil {
		return err
	} else if err := waitToast(ctx, cdp, "[clipboard] notice: image copied from the host", s); err != nil {
		return err
	}

	// 3. Files through the file picker: no paste key; downloaded only after a tap
	dir, err := os.MkdirTemp(profileRoot(), "downloads-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := cdp.call(ctx, "Browser.setDownloadBehavior", map[string]any{"behavior": "allow", "downloadPath": dir}); err != nil {
		return fmt.Errorf("Browser.setDownloadBehavior: %w", err)
	}
	if _, err := evaluate(ctx, cdp, chooseFilesJS()); err != nil {
		return err
	}
	if err := expectWithout(ctx, lines, []check{
		{"[clipboard] two files were sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=file$`)},
		{"[clipboard] the host announced the files back", regexp.MustCompile(`^SELFTEST clip available kind=file items=2 secret=false$`)},
	}, regexp.MustCompile(`^SELFTEST clip (paste key sent|received kind=file)`), "[clipboard] files must not be followed by the paste key or downloaded without a tap"); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `(window.__y2Toasts || []).find((t) => t.includes('y2clipFILEmarker')) || ''`); err != nil {
		return err
	} else if !strings.Contains(v, "y2clipFILEmarker-report") || !strings.Contains(v, "y2clipFILEmarker-\u65e5\u672c\u8a9e") {
		return fmt.Errorf("[clipboard] the notice does not show the file names: %q", v)
	}
	fmt.Println("  ✔ [clipboard] the notice shows the names of the files sent")
	if _, err := waitJS(ctx, cdp, `String(!document.getElementById('clip-bar').hidden && !document.getElementById('clip-download').hidden)`, "true", 5*time.Second); err != nil {
		return fmt.Errorf("[clipboard] the \"Download\" button is not shown: %w", err)
	}
	want, err := uiFormat(lang, "Host clipboard: files ({n})", map[string]string{"n": "2"})
	if err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `document.getElementById('clip-avail').textContent`); err != nil || v != want {
		return fmt.Errorf("[clipboard] the bar shows %q, want %q (%v)", v, want, err)
	}
	fmt.Printf("  ✔ [clipboard] the bar offers the host's files with \"Download\" (%q)\n", want)
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		return fmt.Errorf("[clipboard] something was downloaded before the tap (%d entries)", len(ents))
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('clip-download').click(), 'ok'`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] the files were fetched after the tap", regexp.MustCompile(`^SELFTEST clip received kind=file items=2$`)}}); err != nil {
		return err
	}
	if err := waitDownloads(ctx, dir, []string{clipFileData1, clipFileData2}); err != nil {
		return err
	}
	fmt.Println("  ✔ [clipboard] both files were saved as browser downloads with their contents")
	prefix, err := uiFormat(lang, "Downloaded from host: {names}", map[string]string{"names": ""})
	if err != nil {
		return err
	}
	if v, err := waitJS(ctx, cdp, fmt.Sprintf(`String((window.__y2Toasts || []).some((t) => t.startsWith(%q) && t.includes('y2clipFILEmarker')))`, prefix), "true", 5*time.Second); err != nil {
		return fmt.Errorf("[clipboard] no download notice with the file names (%s, %v)", v, err)
	}
	fmt.Println("  ✔ [clipboard] the download notice shows the file names")

	// 4. The device restriction: turning text off to the host
	if _, err := evaluate(ctx, cdp, deviceBoxJS("to_host", "text", "(b.click(), b.checked)")); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] the device turned off text to the host (clip_restrict)",
		regexp.MustCompile(`^SELFTEST clip restrict to_host=image,file to_client=text,image,file$`)}}); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, pasteTextJS(clipText)); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] the client did not send text turned off on the device",
		regexp.MustCompile(`^SELFTEST clip not sent kind=text reason=disabled$`)}}); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestClipRaw({type: 'clip_offer', id: 777001, kind: 'text', items: [{size: 3}]})`); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] the gateway rejected a forged text offer after the device turned text off",
		regexp.MustCompile(`^SELFTEST clip recv clip_reject reason=disabled$`)}}); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, deviceBoxJS("to_host", "text", "(b.click(), b.checked)")); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] the device turned text on again",
		regexp.MustCompile(`^SELFTEST clip restrict to_host=text,image,file to_client=text,image,file$`)}}); err != nil {
		return err
	}

	// 5. Secure input scenes (English first)
	if err := checkSceneUI(ctx, cdp, lang); err != nil {
		return err
	}

	// 6. Japanese: switch the HUD language, send text once more, check the notices and the scene indicator
	other := map[string]string{"en": "ja", "ja": "en"}[lang]
	if err := setLangSelect(ctx, cdp, other); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, pasteTextJS(clipText+" 2")); err != nil {
		return err
	}
	if err := expect(ctx, lines, []check{{"[clipboard] text went round once more", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)}}); err != nil {
		return err
	}
	if s, err := uiFormatNested(other, "Copied from host: {what}", "what", "text"); err != nil {
		return err
	} else if err := waitToast(ctx, cdp, "[clipboard] notice in "+other, s); err != nil {
		return err
	}
	if err := checkSceneUI(ctx, cdp, other); err != nil {
		return err
	}
	if err := setLangSelect(ctx, cdp, "auto"); err != nil {
		return err
	}

	// 7. Screen sharing stopped on the host (capture_closed): the notice stays in the bar; no automatic reconnect
	want, err = uiText(lang, "Screen sharing was stopped on the host. Reconnect to start it again.")
	if err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'capture_closed', reason: 'external'})`); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `(() => { const a = document.getElementById('st-alert'); return a.hidden ? '(hidden)' : a.textContent; })()`); err != nil || v != want {
		return fmt.Errorf("[capture_closed] the bar shows %q, want %q (%v)", v, want, err)
	}
	if err := waitToast(ctx, cdp, "[capture_closed] notice", want); err != nil {
		return err
	}
	return nil
}

// uiFormatNested formats key with one variable that is itself a translated key.
func uiFormatNested(lang, key, v, vkey string) (string, error) {
	inner, err := uiText(lang, vkey)
	if err != nil {
		return "", err
	}
	return uiFormat(lang, key, map[string]string{v: inner})
}

func setLangSelect(ctx context.Context, cdp *client, pref string) error {
	_, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.getElementById('lang-select');
	  s.value = %q; s.dispatchEvent(new Event('change', {bubbles: true})); return 'ok'; })()`, pref))
	return err
}

// checkSceneUI delivers input_scene and secure_input_refused on the page and checks what the HUD shows.
func checkSceneUI(ctx context.Context, cdp *client, lang string) error {
	sceneJS := `(() => { const e = document.getElementById('st-scene'); return e.hidden ? '(hidden)' : e.textContent; })()`
	for _, s := range []struct{ scene, key string }{
		{"password", "Password field: sent as keystrokes"},
		{"locked", "Lock screen: sent as keystrokes"},
		{"unknown", "Lock state unknown: use the key-input field for passwords"},
		{"normal", ""},
	} {
		want := "(hidden)"
		if s.key != "" {
			var err error
			if want, err = uiText(lang, s.key); err != nil {
				return err
			}
		}
		if _, err := evaluate(ctx, cdp, fmt.Sprintf(`window.__y2SelftestControl({type: 'input_scene', scene: %q})`, s.scene)); err != nil {
			return err
		}
		if v, err := evaluate(ctx, cdp, sceneJS); err != nil || v != want {
			return fmt.Errorf("[scene] %s (%s): the HUD shows %q, want %q (%v)", s.scene, lang, v, want, err)
		}
		fmt.Printf("  ✔ [scene] %s (%s): %q\n", s.scene, lang, want)
	}
	want, err := uiText(lang, "This field cannot take these characters (the Japanese keyboard or IME of this device may be on)")
	if err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'secure_input_refused'})`); err != nil {
		return err
	}
	return waitToast(ctx, cdp, "[scene] the refusal notice ("+lang+")", want)
}

// waitDownloads waits until dir holds finished files with exactly the given contents.
func waitDownloads(ctx context.Context, dir string, contents []string) error {
	end := time.Now().Add(15 * time.Second)
	for {
		var got []string
		ents, _ := os.ReadDir(dir)
		pending := false
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".crdownload") {
				pending = true
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err == nil {
				got = append(got, string(b))
			}
		}
		slices.Sort(got)
		want := slices.Clone(contents)
		slices.Sort(want)
		if !pending && slices.Equal(got, want) {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("[clipboard] the downloads are not as expected: %d files, pending=%v", len(got), pending)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// parseClipServer parses -clipboard-server: "to_host=text,image to_client=" (empty: off).
func parseClipServer(s string) (toHost, toClient []string, err error) {
	got := map[string][]string{}
	for _, f := range strings.Fields(s) {
		k, v, ok := strings.Cut(f, "=")
		if !ok || (k != "to_host" && k != "to_client") {
			return nil, nil, fmt.Errorf("-clipboard-server: bad item %q", f)
		}
		var l []string
		for _, x := range strings.Split(v, ",") {
			if x == "" {
				continue
			}
			if !slices.Contains(clipKinds, x) {
				return nil, nil, fmt.Errorf("-clipboard-server: unknown kind %q", x)
			}
			l = append(l, x)
		}
		got[k] = l
	}
	return got["to_host"], got["to_client"], nil
}

var clipKinds = []string{"text", "image", "file"}

// runClipboardServer checks a gateway with a restricted server policy.
func runClipboardServer(ctx context.Context, cdp *client, lines <-chan string, toHost, toClient []string) error {
	fmt.Println("--- clipboard sharing with a restricted server policy")
	if _, err := waitJS(ctx, cdp, `String(!document.getElementById('clip-row').hidden)`, "true", 10*time.Second); err != nil {
		return fmt.Errorf("[clipboard] the clipboard row is not shown: %w", err)
	}
	pol, err := evaluate(ctx, cdp, `(() => { const p = Y2Clipboard && document.getElementById('clip-device').querySelectorAll('input');
	  return JSON.stringify([...p].map((b) => [b.dataset.dir, b.dataset.kind, b.disabled, b.checked, !b.parentElement.querySelector('.clip-off').hidden])); })()`)
	if err != nil {
		return err
	}
	var boxes [][]any
	if err := json.Unmarshal([]byte(pol), &boxes); err != nil || len(boxes) != 6 {
		return fmt.Errorf("[clipboard] cannot read the device settings: %s", pol)
	}
	allowed := map[string][]string{"to_host": toHost, "to_client": toClient}
	for _, b := range boxes {
		dir, kind := b[0].(string), b[1].(string)
		disabled, checked, offShown := b[2].(bool), b[3].(bool), b[4].(bool)
		ok := slices.Contains(allowed[dir], kind)
		if disabled == ok || offShown == ok || (!ok && checked) {
			return fmt.Errorf("[clipboard] %s %s: disabled=%v checked=%v \"disabled by the server\"=%v, but the server allows it: %v", dir, kind, disabled, checked, offShown, ok)
		}
	}
	fmt.Println("  ✔ [clipboard] kinds the server disabled are shown as \"disabled by the server\" and cannot be turned on")
	// Clicking a disabled checkbox does nothing
	for _, k := range clipKinds {
		if slices.Contains(toHost, k) {
			continue
		}
		if v, err := evaluate(ctx, cdp, deviceBoxJS("to_host", k, "(b.click(), b.checked)")); err != nil || v != "false" {
			return fmt.Errorf("[clipboard] the disabled checkbox for %s could be turned on (%s, %v)", k, v, err)
		}
	}
	// The device claims everything; the gateway still rejects what the server disabled
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestClipRaw({type: 'clip_restrict', to_host: ['text', 'image', 'file'], to_client: ['text', 'image', 'file']})`); err != nil {
		return err
	}
	id := 888001
	for _, k := range clipKinds {
		var js string
		switch {
		case !slices.Contains(toHost, k):
			item := `{size: 3}`
			if k == "file" {
				item = `{size: 3, name: 'x.txt'}`
			}
			js = fmt.Sprintf(`window.__y2SelftestClipRaw({type: 'clip_offer', id: %d, kind: %q, items: [%s]})`, id, k, item)
		case !slices.Contains(toClient, k):
			js = fmt.Sprintf(`window.__y2SelftestClipRaw({type: 'clip_fetch', id: %d, kind: %q})`, id, k)
		default:
			continue
		}
		id++
		if _, err := evaluate(ctx, cdp, js); err != nil {
			return err
		}
		if err := expect(ctx, lines, []check{{"[clipboard] the gateway rejected " + k + " (disabled by the server, although the device allows it)",
			regexp.MustCompile(`^SELFTEST clip recv clip_reject reason=disabled$`)}}); err != nil {
			return err
		}
	}
	return nil
}
