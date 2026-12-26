package main

import "github.com/jyz002xyz/y2-remote/gateway/internal/lang"

// catalogs maps a language to its translations (messages_ja.go; see internal/lang).
var catalogs = lang.Catalogs{"ja": messagesJA}

// tr returns the translation of the English message key.
func (c *cli) tr(key string) string { return lang.Printer{Lang: c.lang, Catalogs: catalogs}.T(key) }

// trf formats the translated message key with args (same verbs, same order in every language).
func (c *cli) trf(key string, args ...any) string {
	return lang.Printer{Lang: c.lang, Catalogs: catalogs}.Tf(key, args...)
}
