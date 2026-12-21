package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Display language checks (added 2026-12-19: the browser client is English by default and can be shown in Japanese).
//
// -lang makes Chrome use that UI language: the --lang / --accept-lang flags, plus the Accept-Language and
// navigator.language(s) override of Emulation.setUserAgentOverride (which headless Chrome honours reliably) and
// Emulation.setLocaleOverride (Intl). The client then picks the language when the device has no choice of its own and
// the server default is "auto". checkPageLang verifies the result on the page, using the expected Japanese texts from
// the client's own catalog (web/i18n/ja.js), so this tool keeps no copies of the translations.

var (
	browserLang string // -lang: "", "en" or "ja"
	langSwitch  bool   // -lang-switch
	webDir      string // -web-dir
)

// chromeLangArgs returns the Chrome flags for -lang.
func chromeLangArgs() []string {
	if browserLang == "" {
		return nil
	}
	return []string{"--lang=" + browserLang, "--accept-lang=" + acceptLanguage()}
}

// acceptLanguage returns the Accept-Language / navigator.languages list for -lang ("" when not set).
func acceptLanguage() string {
	switch browserLang {
	case "ja":
		return "ja-JP,ja"
	case "en":
		return "en-US,en"
	}
	return ""
}

func localeOf(lang string) string {
	if lang == "ja" {
		return "ja-JP"
	}
	return "en-US"
}

// emulateLanguage applies -lang to the page target before the first navigation.
func emulateLanguage(ctx context.Context, cdp *client) error {
	if browserLang == "" {
		return nil
	}
	r, err := cdp.call(ctx, "Browser.getVersion", nil)
	if err != nil {
		return fmt.Errorf("Browser.getVersion: %w", err)
	}
	var v struct {
		UserAgent string `json:"userAgent"`
	}
	if err := json.Unmarshal(r, &v); err != nil || v.UserAgent == "" {
		return fmt.Errorf("cannot read Chrome's user agent: %s", r)
	}
	if _, err := cdp.call(ctx, "Emulation.setUserAgentOverride", map[string]any{"userAgent": v.UserAgent, "acceptLanguage": acceptLanguage()}); err != nil {
		return fmt.Errorf("Emulation.setUserAgentOverride: %w", err)
	}
	if _, err := cdp.call(ctx, "Emulation.setLocaleOverride", map[string]any{"locale": localeOf(browserLang)}); err != nil {
		return fmt.Errorf("Emulation.setLocaleOverride: %w", err)
	}
	fmt.Printf("SELFTEST-CDP browser language %s (Accept-Language %s)\n", browserLang, acceptLanguage())
	return nil
}

var (
	catalogOnce sync.Once
	catalogJa   map[string]string
	catalogErr  error
	// One entry per line: 'English source': 'Japanese text',  (single-quoted JS strings, optional trailing comment)
	reCatalogLine = regexp.MustCompile(`^\s*'((?:[^'\\]|\\.)*)'\s*:\s*'((?:[^'\\]|\\.)*)'\s*,?\s*(?://.*)?$`)
	reJSEscape    = regexp.MustCompile(`\\(u[0-9a-fA-F]{4}|.)`)
	rePlaceholder = regexp.MustCompile(`\{[a-zA-Z0-9_]+\}`)
)

func unescapeJS(s string) string {
	return reJSEscape.ReplaceAllStringFunc(s, func(m string) string {
		switch c := m[1:]; {
		case c == "n":
			return "\n"
		case c == "t":
			return "\t"
		case len(c) == 5 && c[0] == 'u':
			var r rune
			fmt.Sscanf(c[1:], "%04x", &r)
			return string(r)
		default:
			return c
		}
	})
}

// loadCatalog reads <web-dir>/i18n/ja.js once.
func loadCatalog() (map[string]string, error) {
	catalogOnce.Do(func() {
		path := filepath.Join(webDir, "i18n", "ja.js")
		f, err := os.Open(path)
		if err != nil {
			catalogErr = fmt.Errorf("cannot read the Japanese catalog: %w", err)
			return
		}
		defer f.Close()
		catalogJa = map[string]string{}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for sc.Scan() {
			if m := reCatalogLine.FindStringSubmatch(sc.Text()); m != nil {
				catalogJa[unescapeJS(m[1])] = unescapeJS(m[2])
			}
		}
		catalogErr = sc.Err()
		if catalogErr == nil && len(catalogJa) == 0 {
			catalogErr = fmt.Errorf("no entries found in %s", path)
		}
	})
	return catalogJa, catalogErr
}

// uiText returns the text of the English source key as shown in lang.
func uiText(lang, key string) (string, error) {
	if lang != "ja" {
		return key, nil
	}
	c, err := loadCatalog()
	if err != nil {
		return "", err
	}
	v, ok := c[key]
	if !ok {
		return "", fmt.Errorf("no Japanese text for %q in %s", key, filepath.Join(webDir, "i18n", "ja.js"))
	}
	return v, nil
}

// uiPattern returns a regular expression for the text of key in lang, where each {placeholder} matches a number.
func uiPattern(lang, key string) (*regexp.Regexp, error) {
	s, err := uiText(lang, key)
	if err != nil {
		return nil, err
	}
	parts := rePlaceholder.Split(s, -1)
	for i := range parts {
		parts[i] = regexp.QuoteMeta(parts[i])
	}
	return regexp.Compile(strings.Join(parts, `[0-9]+`))
}

// pageLang returns the language the client shows (Y2I18n.lang()).
func pageLang(ctx context.Context, cdp *client) (string, error) {
	l, err := evaluate(ctx, cdp, `window.Y2I18n ? window.Y2I18n.lang() : ''`)
	if err != nil {
		return "", err
	}
	if l != "en" && l != "ja" {
		return "", fmt.Errorf("cannot tell the page language (Y2I18n.lang() = %q)", l)
	}
	return l, nil
}

type pageLangState struct {
	Nav     string   `json:"nav"`
	Navs    []string `json:"navs"`
	Lang    string   `json:"lang"`
	Pref    string   `json:"pref"`
	HTML    string   `json:"html"`
	Details string   `json:"details"`
	Conn    string   `json:"conn"`
	Saved   *string  `json:"saved"`
}

func pageLangNow(ctx context.Context, cdp *client) (pageLangState, error) {
	var s pageLangState
	v, err := evaluate(ctx, cdp, `JSON.stringify({nav: navigator.language, navs: navigator.languages, lang: Y2I18n.lang(),
	  pref: Y2I18n.devicePref(), html: document.documentElement.lang,
	  details: document.getElementById('tab-btn-settings').textContent.trim(), conn: document.getElementById('st-conn').textContent.trim(),
	  saved: localStorage.getItem('y2-remote.lang')})`)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal([]byte(v), &s); err != nil {
		return s, fmt.Errorf("cannot read the page language: %s", v)
	}
	saved := "null"
	if s.Saved != nil {
		saved = *s.Saved
	}
	fmt.Printf("  page language: navigator.language=%s languages=%v Y2I18n.lang()=%s devicePref=%s <html lang>=%s saved=%s \"Settings\" tab=%q status=%q\n",
		s.Nav, s.Navs, s.Lang, s.Pref, s.HTML, saved, s.Details, s.Conn)
	return s, nil
}

// checkPageLang checks that the connected page is shown in want: Y2I18n.lang() and <html lang>, a static text
// (the "Settings" tab of the HUD, data-i18n) and a text shown with a message (#st-conn, "Connected").
func checkPageLang(ctx context.Context, cdp *client, want, name string) error {
	s, err := pageLangNow(ctx, cdp)
	if err != nil {
		return err
	}
	details, err := uiText(want, "Settings")
	if err != nil {
		return err
	}
	conn, err := uiText(want, "Connected")
	if err != nil {
		return err
	}
	if s.Lang != want || s.HTML != want || s.Details != details || s.Conn != conn {
		return fmt.Errorf("%s: the page is not shown in %s (want \"Settings\" tab %q and status %q): %+v", name, want, details, conn, s)
	}
	if browserLang != "" && !strings.HasPrefix(strings.ToLower(s.Nav), browserLang) {
		return fmt.Errorf("%s: navigator.language is %q, not %s (the browser language override did not work)", name, s.Nav, browserLang)
	}
	fmt.Printf("  ✔ %s (%s: %q, %q)\n", name, want, details, conn)
	return nil
}

var reReconnectLine = regexp.MustCompile(`^SELFTEST (state=connecting|state=new|state=disconnected|channel open|reconnect|client_event (close|connect)_)`)

// runLangSwitch switches the HUD "Language" select to the other language and then back to "auto", and checks that
// the texts change at once without reconnecting or reloading, and that the choice is saved on the device.
func runLangSwitch(ctx context.Context, cdp *client, lines <-chan string) error {
	fmt.Println("--- switching the display language with the HUD select")
	orig, err := pageLang(ctx, cdp)
	if err != nil {
		return err
	}
	other := map[string]string{"en": "ja", "ja": "en"}[orig]
	if _, err := evaluate(ctx, cdp, `window.__y2LangMark = true`); err != nil {
		return err
	}
	for _, step := range []struct{ pref, lang string }{{other, other}, {"auto", orig}} {
		if _, err := evaluate(ctx, cdp, fmt.Sprintf(`(() => { const s = document.getElementById('lang-select');
		  s.value = %q; s.dispatchEvent(new Event('change', {bubbles: true})); return 'ok'; })()`, step.pref)); err != nil {
			return err
		}
		if err := expectNoReconnect(ctx, lines, []check{
			{fmt.Sprintf("[language] the select set the device choice %s (shown in %s)", step.pref, step.lang), regexp.MustCompile(`^SELFTEST lang pref=` + step.pref + ` lang=` + step.lang + `$`)},
			{"[language] the display language changed to " + step.lang, regexp.MustCompile(`^SELFTEST lang changed lang=` + step.lang + `$`)},
		}, 5*time.Second); err != nil {
			return err
		}
		if err := expectNone(ctx, lines, "[language] no reconnect after switching", reReconnectLine, time.Second); err != nil {
			return err
		}
		if err := checkPageLang(ctx, cdp, step.lang, "[language] the texts switched to "+step.lang+" without reconnecting"); err != nil {
			return err
		}
		s, err := pageLangNow(ctx, cdp)
		if err != nil {
			return err
		}
		wantSaved := step.pref
		if step.pref == "auto" {
			if s.Saved != nil {
				return fmt.Errorf("[language] \"auto\" should remove the saved choice, but %q is saved", *s.Saved)
			}
		} else if s.Saved == nil || *s.Saved != wantSaved {
			return fmt.Errorf("[language] the choice %s is not saved on the device (%v)", wantSaved, s.Saved)
		}
		if s.Pref != step.pref {
			return fmt.Errorf("[language] devicePref is %s, not %s", s.Pref, step.pref)
		}
		fmt.Printf("  ✔ [language] the device choice is %s\n", step.pref)
	}
	if v, err := evaluate(ctx, cdp, `performance.getEntriesByType('navigation').length + ':' + (window.__y2LangMark === true)`); err != nil {
		return err
	} else if v != "1:true" {
		return fmt.Errorf("[language] switching the language reloaded the page (%s)", v)
	}
	fmt.Println("  ✔ [language] the page was not reloaded")
	return nil
}

// expectNoReconnect is expect that fails when a line shows a reconnect, with its own time limit d.
func expectNoReconnect(ctx context.Context, lines <-chan string, cs []check, d time.Duration) error {
	dctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	done := make([]bool, len(cs))
	remaining := len(cs)
	for remaining > 0 {
		select {
		case <-dctx.Done():
			var missing []string
			for i, ok := range done {
				if !ok {
					missing = append(missing, cs[i].name)
				}
			}
			return fmt.Errorf("not confirmed in time: %s", strings.Join(missing, "; "))
		case l := <-lines:
			fmt.Println(l)
			if reReconnectLine.MatchString(l) {
				return fmt.Errorf("[language] switching the language reconnected: %s", l)
			}
			for i, ch := range cs {
				if !done[i] && ch.re.MatchString(l) {
					done[i] = true
					remaining--
					fmt.Printf("  ✔ %s\n", ch.name)
				}
			}
		}
	}
	return nil
}
