// Package lang translates what the command line tools print.
//
// Messages are written in English in the code; the English text (a fmt format string) is the key. Translations live in
// one file per language and command (messages_ja.go). A key without a translation is printed in English.
// Logs and --json output never go through it, so they are the same in every language.
package lang

import (
	"fmt"
	"os"
	"strings"
)

// Catalogs maps a language to its translations.
type Catalogs map[string]map[string]string

// Pairs makes the translations of a language from messages that are each followed by their translation.
func Pairs(s ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i < len(s); i += 2 {
		m[s[i]] = s[i+1]
	}
	return m
}

// Printer translates messages to one language.
type Printer struct {
	Lang     string
	Catalogs Catalogs
}

// T returns the translation of the English message key.
func (p Printer) T(key string) string {
	if v := p.Catalogs[p.Lang][key]; v != "" {
		return v
	}
	return key
}

// Tf formats the translated message key with args (same verbs, same order in every language).
func (p Printer) Tf(key string, args ...any) string {
	return fmt.Sprintf(p.T(key), args...)
}

// Env returns the language that the environment asks for.
func Env() string { return Detect(os.Getenv) }

// Detect picks the message language from the environment the way gettext does:
// LC_ALL, then LC_MESSAGES, then LANG decide the locale; "C", "POSIX" or unset means English;
// otherwise LANGUAGE (a colon-separated priority list), when set, takes precedence over the locale's language.
func Detect(getenv func(string) string) string {
	locale := ""
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := getenv(k); v != "" {
			locale = v
			break
		}
	}
	base := strings.SplitN(strings.SplitN(locale, ".", 2)[0], "@", 2)[0]
	if base == "" || base == "C" || base == "POSIX" {
		return "en"
	}
	if l := getenv("LANGUAGE"); l != "" {
		for _, p := range strings.Split(l, ":") {
			if lang := langOf(p); lang != "" {
				return lang
			}
		}
	}
	if lang := langOf(base); lang != "" {
		return lang
	}
	return "en"
}

// langOf returns "en" or "ja" for a locale or language name, or "" for an unsupported one.
func langOf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch {
	case s == "ja" || strings.HasPrefix(s, "ja_") || strings.HasPrefix(s, "ja-") || strings.HasPrefix(s, "ja."):
		return "ja"
	case s == "en" || strings.HasPrefix(s, "en_") || strings.HasPrefix(s, "en-") || strings.HasPrefix(s, "en."):
		return "en"
	}
	return ""
}
