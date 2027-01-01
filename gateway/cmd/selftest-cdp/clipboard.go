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
//     event and the file picker; text and images are followed by the paste key (Ctrl+V), files are not; Ctrl+Shift+V
//     and the HUD's "Paste into terminal" are followed by Ctrl+Shift+V
//   - what comes back is copied to the browser's clipboard automatically (text, image) or downloaded after a tap on
//     "Download" (files, into a temporary directory), and the contents are compared
//   - the device restriction turns a kind off (the client refuses, and the gateway rejects a forged offer)
//   - the notifications are shown in English and, after switching the HUD language, in Japanese
//   - what to press while the browser asks about reading the clipboard, and "Try again" after a refusal (clipask.go)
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

// clipReachJS opens the HUD panel on the Transfer tab with the bar's "Clipboard" button and reports: the tab shown and
// its first row; which of the clipboard state line and the device checkboxes are not fully visible, or not the element
// under their center; the number of lines of the state line; and whether the HUD or the panel scrolls. Then the panel
// goes back to how it was.
const clipReachJS = `new Promise((res) => {
  const d = document.getElementById('hud-details'), hud = document.getElementById('hud');
  const shownTab = () => { const p = [...d.querySelectorAll('.tab')].find((e) => !e.hidden); return p ? p.dataset.tab : ''; };
  const wasHidden = d.hidden, prevTab = shownTab();
  if (wasHidden || prevTab !== 'transfer') document.getElementById('clip-open').click();
  setTimeout(() => {
    const sc = hud.classList.contains('details-float') ? d : hud;
    setTimeout(() => {
      const box = sc.getBoundingClientRect(), top = Math.max(box.top, 0), bottom = Math.min(box.bottom, innerHeight);
      const state = document.getElementById('clip-state');
      const targets = [state, ...document.querySelectorAll('#clip-device input')];
      const name = (e) => e === state ? 'state' : e.dataset.dir + '.' + e.dataset.kind;
      const notVisible = targets.filter((e) => { const q = e.getBoundingClientRect();
        if (q.width === 0 || q.height === 0 || q.top < top - 0.5 || q.bottom > bottom + 0.5) return true;
        const hit = document.elementFromPoint(q.left + Math.min(q.width / 2, 20), q.top + q.height / 2);
        return !(hit === e || e.contains(hit)); }).map(name);
      const lineCount = (e) => { const range = document.createRange(); range.selectNodeContents(e);
        return new Set([...range.getClientRects()].map((r) => Math.round(r.top))).size; };
      // the longest state (automatic copy, files waiting) in English and Japanese, on a copy of the line
      const all = ['text', 'image', 'file'];
      const longest = Y2Clipboard.hostState({server: {to_client: all}, device: {to_host: all, to_client: all}, scene: 'normal',
        auto: true, available: {kind: 'file', items: new Array(20).fill({}), secret: false}}).message;
      const copy = state.cloneNode(false); copy.removeAttribute('id'); state.after(copy);
      const prevLang = Y2I18n.lang(); let lines = 0;
      for (const l of ['en', 'ja']) { Y2I18n.setLang(l); Y2I18n.setText(copy, longest); lines = Math.max(lines, lineCount(copy)); }
      Y2I18n.setLang(prevLang); copy.remove();
      const tab = shownTab();
      const panel = document.getElementById('tab-' + tab);
      const rows = panel ? [...panel.children].filter((e) => e.getClientRects().length > 0) : [];
      const first = rows[0] && rows[0].id;
      const scrolls = [hud, d].some((e) => e.scrollHeight > e.clientHeight + 1 || e.scrollWidth > e.clientWidth + 1);
      if (wasHidden) document.getElementById('hud-more').click();
      else if (prevTab !== 'transfer') document.getElementById('tab-btn-' + prevTab).click();
      res(JSON.stringify({tab, first, notVisible, lines, scrolls, targets: targets.length}));
    }, 300);
  }, 400); })`

// checkClipRowsReachable checks the Transfer tab at desktop and phone sizes: the bar's "Clipboard" button opens it, the
// clipboard row is its content, its state line and the per-device switches ("To host", "To this device") are visible,
// the state line takes at most two lines on a phone, and nothing scrolls. Seen on a real device 2026-12-20: on a phone
// held sideways the "To this device" row was below the edge and nothing showed that the panel scrolls; since
// 2026-12-21 the panel is split into tabs so that it does not scroll at all.
func checkClipRowsReachable(ctx context.Context, cdp *client) error {
	type size struct {
		w, h   int
		mobile bool
	}
	sizes := []size{{1280, 800, false}, {390, 664, true}, {375, 667, true}, {667, 300, true}}
	defer func() {
		_, _ = cdp.call(ctx, "Emulation.clearDeviceMetricsOverride", map[string]any{})
	}()
	for _, s := range sizes {
		if _, err := cdp.call(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{"width": s.w, "height": s.h, "deviceScaleFactor": 1, "mobile": s.mobile}); err != nil {
			return fmt.Errorf("Emulation.setDeviceMetricsOverride: %w", err)
		}
		v, err := evaluateAwait(ctx, cdp, clipReachJS)
		if err != nil {
			return err
		}
		var r struct {
			Tab, First     string
			NotVisible     []string
			Lines, Targets int
			Scrolls        bool
		}
		if err := json.Unmarshal([]byte(v), &r); err != nil {
			return fmt.Errorf("[clipboard] reach check: %q: %w", v, err)
		}
		where := fmt.Sprintf("%dx%d", s.w, s.h)
		if r.Tab != "transfer" || r.First != "clip-row" {
			return fmt.Errorf("[clipboard] %s: the \"Clipboard\" button did not open the Transfer tab with the clipboard row (tab %q, first row %q)", where, r.Tab, r.First)
		}
		if r.Targets != 7 || len(r.NotVisible) > 0 {
			return fmt.Errorf("[clipboard] %s: not visible in the Transfer tab: %v (%d checked)", where, r.NotVisible, r.Targets)
		}
		if r.Lines < 1 || (s.mobile && r.Lines > 2) {
			return fmt.Errorf("[clipboard] %s: the longest state line takes %d lines (want 1 or 2 on a phone, English and Japanese)", where, r.Lines)
		}
		if r.Scrolls {
			return fmt.Errorf("[clipboard] %s: the HUD or its panel scrolls with the Transfer tab open", where)
		}
		fmt.Printf("  ✔ [clipboard] %s: the \"Clipboard\" button opens the Transfer tab (longest state line, en/ja: %d line(s)); its state line and \"To host\" / \"To this device\" are visible and nothing scrolls\n",
			where, r.Lines)
	}
	return nil
}

// clipStateJS returns the clipboard state line's code, waiting kind and text.
const clipStateJS = `(() => { const s = document.getElementById('clip-state');
  return JSON.stringify({code: s.dataset.state, waiting: s.dataset.waiting, text: s.textContent}); })()`

type clipState struct{ Code, Waiting, Text string }

func readClipState(ctx context.Context, cdp *client) (clipState, error) {
	var st clipState
	v, err := evaluate(ctx, cdp, clipStateJS)
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal([]byte(v), &st)
}

// waitClipState waits until the state line has the code (and, if not empty, the waiting kind).
func waitClipState(ctx context.Context, cdp *client, code, waiting string) (clipState, error) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := readClipState(ctx, cdp)
		if err == nil && st.Code == code && (waiting == "" || st.Waiting == waiting) {
			return st, nil
		}
		if time.Now().After(deadline) {
			return st, fmt.Errorf("[clipboard] the state line is %q/%q (%q), want %q/%q (%v)", st.Code, st.Waiting, st.Text, code, waiting, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// checkClipStates checks that the state line follows "To this device" on this device and the lock state of the host
// (Chrome copies automatically: text and images automatically, files with a button).
func checkClipStates(ctx context.Context, cdp *client) error {
	st, err := waitClipState(ctx, cdp, "auto+tap", "none")
	if err != nil {
		return err
	}
	fmt.Printf("  ✔ [clipboard] the state line: automatic copy for text and images, a button for files, nothing waiting (%q)\n", st.Text)
	for _, k := range clipKinds {
		if _, err := evaluate(ctx, cdp, deviceBoxJS("to_client", k, "(b.click(), b.checked)")); err != nil {
			return err
		}
	}
	if st, err = waitClipState(ctx, cdp, "off-device", ""); err != nil {
		return err
	}
	fmt.Printf("  ✔ [clipboard] the state line: off on this device when \"To this device\" is unchecked (%q)\n", st.Text)
	for _, k := range clipKinds {
		if v, err := evaluate(ctx, cdp, deviceBoxJS("to_client", k, "(b.click(), b.checked)")); err != nil || v != "true" {
			return fmt.Errorf("[clipboard] cannot turn \"To this device\" %s back on (%s, %v)", k, v, err)
		}
	}
	for _, sc := range []string{"locked", "unknown"} {
		if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'input_scene', scene: '`+sc+`'})`); err != nil {
			return err
		}
		if st, err = waitClipState(ctx, cdp, sc, ""); err != nil {
			return err
		}
		fmt.Printf("  ✔ [clipboard] the state line: paused while the input scene is %s (%q)\n", sc, st.Text)
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'input_scene', scene: 'normal'})`); err != nil {
		return err
	}
	_, err = waitClipState(ctx, cdp, "auto+tap", "none")
	return err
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
	if err := checkClipStates(ctx, cdp); err != nil {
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

	// 1b. Ctrl+Shift+V (the terminals' paste key): the same paste, followed by Ctrl+Shift+V instead of Ctrl+V
	if err := checkTerminalPaste(ctx, cdp, lines); err != nil {
		return err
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
	st, err := waitClipState(ctx, cdp, "auto+tap", "file")
	if err != nil {
		return err
	}
	if strings.Contains(st.Text, "y2clipFILEmarker") || strings.Contains(st.Text, clipFileData1) || !strings.Contains(st.Text, "2") {
		return fmt.Errorf("[clipboard] the state line must name the kind and the count only: %q", st.Text)
	}
	fmt.Printf("  ✔ [clipboard] the state line shows files waiting with their count, without names (%q)\n", st.Text)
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
	if err := checkInputBlocked(ctx, cdp, lang); err != nil {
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
	if err := checkInputBlocked(ctx, cdp, other); err != nil {
		return err
	}
	if err := setLangSelect(ctx, cdp, "auto"); err != nil {
		return err
	}
	// The hint while the browser asks, and "Try again" (clipask.go)
	if err := checkClipAsk(ctx, cdp, lines, lang, other); err != nil {
		return err
	}

	// 7. Screen sharing stopped on the host (capture_closed): it stays stopped, and no old picture stays on the screen
	return checkStopped(ctx, cdp, lang)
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

// onePaste puts text on the browser's clipboard and sees to it that the next V key press pastes it exactly once. Chrome's own
// paste comes with the key press itself and goes the way a person's does; only if this Chrome makes none, the page fires one
// right after the key, before its fallback (400 ms). __y2PasteOver says which one it was, and what is left in the field.
func onePaste(text string) string {
	return fmt.Sprintf(`(async () => {
	  await navigator.clipboard.writeText(%q);
	  let by = 'none';
	  const seen = (ev) => { by = ev.isTrusted ? 'the browser' : 'the test'; };
	  const key = (ev) => { if (ev.code !== 'KeyV') return; window.removeEventListener('keydown', key, true);
	    setTimeout(() => { if (by === 'none') %s; }, 0); };
	  window.addEventListener('paste', seen, true);
	  window.addEventListener('keydown', key, true);
	  window.__y2PasteOver = () => { window.removeEventListener('paste', seen, true);
	    return 'pasted by ' + by + ', left in the field: ' + JSON.stringify(document.getElementById('sink').value.replace('\u200b', '')); }; // (app.js SENTINEL)
	  return 'ok'; })()`, text, pasteTextJS(text))
}

// expectOnce is expectWithout that also fails when one of the lines comes a second time, until d after the last of them.
func expectOnce(ctx context.Context, lines <-chan string, cs []check, bad *regexp.Regexp, badName string, d time.Duration) error {
	done := make([]bool, len(cs))
	remaining := len(cs)
	var end <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			var missing []string
			for i, ok := range done {
				if !ok {
					missing = append(missing, cs[i].name)
				}
			}
			return fmt.Errorf("not confirmed in time: %s", strings.Join(missing, "; "))
		case <-end:
			return nil
		case l := <-lines:
			fmt.Println(l)
			if bad.MatchString(l) {
				return fmt.Errorf("%s: %s", badName, l)
			}
			for i, c := range cs {
				if !c.re.MatchString(l) {
					continue
				}
				if done[i] {
					return fmt.Errorf("%s: a second time: %s", c.name, l)
				}
				done[i] = true
				fmt.Printf("  ✔ %s\n", c.name)
				if remaining--; remaining == 0 {
					end = time.After(d)
				}
			}
		}
	}
}

// checkTerminalPaste presses Ctrl+Shift+V on the input field with one paste (onePaste), and checks that the text goes to the
// host once, followed by Ctrl+Shift+V once, and neither Ctrl+V nor typed text. The held Ctrl and Shift were sent as keys and
// are released before the paste key, so ShiftLeft releases are expected here.
func checkTerminalPaste(ctx context.Context, cdp *client, lines <-chan string) error {
	allowShiftUp = true
	defer func() { allowShiftUp = false }()
	other := regexp.MustCompile(`^SELFTEST (clip (paste key sent$|paste fallback|not sent)|echo KEY KeyV down mods=\[ctrl\]|sent input text)`)
	const settled = 600 * time.Millisecond // longer than the page's fallback
	drainLines(ctx, lines, 200*time.Millisecond)
	if _, err := evaluate(ctx, cdp, `(document.getElementById('sink').focus(), 'ok')`); err != nil {
		return err
	}
	key := func(typ, k, code string, vk, mods int) error {
		p := map[string]any{"type": typ, "key": k, "code": code, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk, "modifiers": mods}
		_, err := cdp.call(ctx, "Input.dispatchKeyEvent", p)
		return err
	}
	if _, err := evaluateAwait(ctx, cdp, onePaste(clipText+" term")); err != nil {
		return err
	}
	// CDP modifiers: Ctrl = 2, Shift = 8
	for _, k := range []struct {
		typ, key, code string
		vk, mods       int
	}{
		{"rawKeyDown", "Control", "ControlLeft", 17, 2},
		{"rawKeyDown", "Shift", "ShiftLeft", 16, 10},
		{"rawKeyDown", "V", "KeyV", 86, 10},
	} {
		if err := key(k.typ, k.key, k.code, k.vk, k.mods); err != nil {
			return err
		}
	}
	for _, k := range []struct {
		key, code string
		vk, mods  int
	}{{"V", "KeyV", 86, 10}, {"Shift", "ShiftLeft", 16, 2}, {"Control", "ControlLeft", 17, 0}} {
		if err := key("keyUp", k.key, k.code, k.vk, k.mods); err != nil {
			return err
		}
	}
	if err := expectOnce(ctx, lines, []check{
		{"[clipboard] Ctrl+Shift+V: the text was sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard] Ctrl+Shift+V: the terminals' paste key followed", regexp.MustCompile(`^SELFTEST clip paste key sent terminal$`)},
		{"[clipboard] Ctrl+Shift+V: Ctrl+Shift+V reached the mock", regexp.MustCompile(`^SELFTEST echo KEY KeyV down mods=\[shift,ctrl\]`)},
		{"[clipboard] Ctrl+Shift+V: the host announced the text back", regexp.MustCompile(`^SELFTEST clip available kind=text items=1 secret=false$`)},
		{"[clipboard] Ctrl+Shift+V: the text was fetched again", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}, other, "[clipboard] Ctrl+Shift+V: something else was sent", settled); err != nil {
		return err
	}
	how, err := evaluate(ctx, cdp, `window.__y2PasteOver()`)
	if err != nil {
		return err
	}
	if how != `pasted by the browser, left in the field: ""` && how != `pasted by the test, left in the field: ""` {
		return fmt.Errorf("[clipboard] Ctrl+Shift+V: %s", how)
	}
	fmt.Println("  ✔ [clipboard] Ctrl+Shift+V: once, and nothing else (" + how + ")")
	// The HUD's "Paste into terminal" (for devices without Ctrl+Shift+V): reads the browser clipboard (the text that came
	// back above), sends it and then Ctrl+Shift+V
	if _, err := evaluate(ctx, cdp, `(document.getElementById('clip-send-term').click(), 'ok')`); err != nil {
		return err
	}
	return expectOnce(ctx, lines, []check{
		{"[clipboard] Paste into terminal: the text was sent to the host", regexp.MustCompile(`^SELFTEST clip sent kind=text$`)},
		{"[clipboard] Paste into terminal: the terminals' paste key followed", regexp.MustCompile(`^SELFTEST clip paste key sent terminal$`)},
		{"[clipboard] Paste into terminal: Ctrl+Shift+V reached the mock", regexp.MustCompile(`^SELFTEST echo KEY KeyV down mods=\[shift,ctrl\]`)},
		{"[clipboard] Paste into terminal: the text was fetched again", regexp.MustCompile(`^SELFTEST clip received kind=text items=1$`)},
	}, other, "[clipboard] Paste into terminal: something else was sent", settled)
}

// inputBlockedKey is the key that makes the mock helper toggle input_blocked (mockhelper -input-blocked-key; the
// selftest script starts the mock with it).
const inputBlockedKey = "F24"

// captureClosedKey is the key that makes the mock helper report capture_closed (mockhelper -capture-closed-key).
const captureClosedKey = "F23"

// holdCursorKey is the key that ends the mock helper's pretended moves of the cursor (mockhelper -hold-cursor-key).
const holdCursorKey = "F22"

// pressMockKey presses a key that the mock helper takes as a command.
func pressMockKey(ctx context.Context, cdp *client, key string, vk int) error {
	// Keys reach the gateway only when no form control has the focus (onDocKey)
	if _, err := evaluate(ctx, cdp, `(document.activeElement && document.activeElement.blur(), 'ok')`); err != nil {
		return err
	}
	for _, typ := range []string{"rawKeyDown", "keyUp"} {
		p := map[string]any{"type": typ, "key": key, "code": key, "windowsVirtualKeyCode": vk, "nativeVirtualKeyCode": vk}
		if _, err := cdp.call(ctx, "Input.dispatchKeyEvent", p); err != nil {
			return err
		}
	}
	return nil
}

// pictureJS tells whether the picture is covered and what the notice in the middle says.
const pictureJS = `(() => { const v = document.getElementById('video'), n = document.getElementById('no-video');
  return (v.classList.contains('covered') && getComputedStyle(v).filter === 'brightness(0)' ? 'covered' : 'shown') + ' | ' + (n.hidden ? '' : n.textContent); })()`

// checkStopped has the mock helper report that screen sharing was stopped on the host (its video goes on). The picture
// must be covered with the reason, also when the page connects again by itself, until "Reconnect" is pressed. Then the
// same for a helper that leaves: covered at once, shown again with a new picture only.
func checkStopped(ctx context.Context, cdp *client, lang string) error {
	want, err := uiText(lang, `Screen sharing ended on the computer: someone stopped it there, or the screen was locked. Press "Reconnect" to start it again`)
	if err != nil {
		return err
	}
	see := func(name, want string) error {
		if v, err := waitJS(ctx, cdp, pictureJS, want, 15*time.Second); err != nil {
			return fmt.Errorf("[stopped] %s: the page shows %q, want %q (%v)", name, v, want, err)
		}
		fmt.Printf("  ✔ [stopped] %s\n", name)
		return nil
	}
	if err := see("a live picture before", "shown | "); err != nil {
		return err
	}
	if err := pressMockKey(ctx, cdp, captureClosedKey, 134); err != nil {
		return err
	}
	if err := see("the picture is covered and the reason shown", "covered | "+want); err != nil {
		return err
	}
	if v, err := evaluate(ctx, cdp, `(() => { const a = document.getElementById('st-alert'); return a.hidden ? '(hidden)' : a.textContent; })()`); err != nil || v != want {
		return fmt.Errorf("[capture_closed] the bar shows %q, want %q (%v)", v, want, err)
	}
	if err := waitToast(ctx, cdp, "[capture_closed] notice", want); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestRetry()`); err != nil {
		return err
	}
	if err := see("connecting again by itself stays stopped (told by the gateway)", "covered | "+want); err != nil {
		return err
	}
	// Longer than the mock's keyframe interval and the "no picture" wait: nothing may come
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(4 * time.Second):
	}
	if err := see("still covered 4 seconds later", "covered | "+want); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `document.getElementById('reconnect').click(), 'ok'`); err != nil {
		return err
	}
	if err := see("\"Reconnect\" brings the picture back", "shown | "); err != nil {
		return err
	}
	// The helper leaves and comes back (messages as the gateway sends them; the mock's video goes on)
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'helper', connected: false})`); err != nil {
		return err
	}
	gone, err := uiText(lang, "No picture: y2-remote is not running on the computer (its helper is not connected)")
	if err != nil {
		return err
	}
	if err := see("the picture is covered while the helper is gone", "covered | "+gone); err != nil {
		return err
	}
	if _, err := evaluate(ctx, cdp, `window.__y2SelftestControl({type: 'helper', connected: true, platform: 'mock', capabilities: []})`); err != nil {
		return err
	}
	return see("a new picture after the helper came back", "shown | ")
}

// checkInputBlocked has the mock helper report input_blocked (as the Windows helper does while an elevated window is
// in the foreground) and checks that the notice is shown with the expected text and hidden when it ends.
func checkInputBlocked(ctx context.Context, cdp *client, lang string) error {
	want, err := uiText(lang, "A window running as administrator is in front, so the mouse and keys cannot reach the computer. Close or minimize that window at the computer")
	if err != nil {
		return err
	}
	shownJS := `(() => { const e = document.getElementById('input-blocked'); return e.hidden ? '(hidden)' : e.textContent; })()`
	for _, s := range []struct{ name, want string }{{"shown", want}, {"hidden", "(hidden)"}} {
		if err := pressMockKey(ctx, cdp, inputBlockedKey, 135); err != nil {
			return err
		}
		if v, err := waitJS(ctx, cdp, shownJS, s.want, 10*time.Second); err != nil {
			return fmt.Errorf("[input_blocked] %s (%s): the page shows %q, want %q (%v)", s.name, lang, v, s.want, err)
		}
		fmt.Printf("  ✔ [input_blocked] %s (%s)\n", s.name, lang)
	}
	return nil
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
	if len(toClient) == 0 {
		st, err := waitClipState(ctx, cdp, "off-server", "")
		if err != nil {
			return err
		}
		fmt.Printf("  ✔ [clipboard] the state line: host -> this device is off on the server (%q)\n", st.Text)
	}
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
