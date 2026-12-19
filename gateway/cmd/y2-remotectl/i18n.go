package main

import (
	"fmt"
	"os"
	"strings"
)

// Messages are written in English in the code; the English text (a fmt format string) is the key.
// Translations live in one file per language (messages_ja.go). A key without a translation is printed in English.
// The --json output never goes through the catalog, so it is the same in every language.

// catalogs maps a language to its translations.
var catalogs = map[string]map[string]string{
	"ja": messagesJA,
}

// detectLang picks the message language from the environment the way gettext does:
// LC_ALL, then LC_MESSAGES, then LANG decide the locale; "C", "POSIX" or unset means English;
// otherwise LANGUAGE (a colon-separated priority list), when set, takes precedence over the locale's language.
func detectLang(getenv func(string) string) string {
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

func envLang() string { return detectLang(os.Getenv) }

// tr returns the translation of the English message key.
func (c *cli) tr(key string) string {
	if m := catalogs[c.lang]; m != nil {
		if v, ok := m[key]; ok && v != "" {
			return v
		}
	}
	return key
}

// trf formats the translated message key with args (same verbs, same order in every language).
func (c *cli) trf(key string, args ...any) string {
	return fmt.Sprintf(c.tr(key), args...)
}
