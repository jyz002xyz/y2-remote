package safefile

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxNameBytes is the longest file name SanitizeName returns (UTF-8 bytes), leaving room for " (NNN)" within the 255
// bytes most file systems allow.
const MaxNameBytes = 200

// maxExtBytes is the longest extension kept when a name is shortened.
const maxExtBytes = 20

// reservedNames are the Windows device names (compared case-insensitively, without the extension). They are changed on
// every host so that files can be copied on to Windows machines unchanged.
var reservedNames = func() map[string]bool {
	m := map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}
	for _, p := range []string{"COM", "LPT"} {
		for _, d := range []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³"} {
			m[p+d] = true
		}
	}
	return m
}()

// SanitizeName turns a file name received from another device into a safe name for a single file in one directory
// (docs/CLIPBOARD.md section 6):
//
//   - invalid UTF-8 is replaced; path separators (/ and \) become "_"; control characters (C0, DEL, C1) and invisible
//     formatting characters that can disguise an extension (bidirectional overrides, zero-width characters, BOM) are
//     removed
//   - a leading "." becomes "_" (no hidden files, no "." or ".."); leading and trailing spaces and trailing dots are
//     removed
//   - Windows reserved names (CON, NUL, COM1, ...) get a leading "_"
//   - the result is at most MaxNameBytes bytes (the extension is kept when it is short); an empty result is "file"
//
// Unicode normalization (NFC) is not applied (golang.org/x/text is not a dependency); names are compared byte-wise.
func SanitizeName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\':
			b.WriteRune('_')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
		case invisible(r):
		default:
			b.WriteRune(r)
		}
	}
	s := strings.TrimSpace(b.String())
	s = strings.TrimRight(s, ". ")
	if strings.HasPrefix(s, ".") {
		s = "_" + s[1:]
	}
	if base, _, _ := strings.Cut(s, "."); reservedNames[strings.ToUpper(strings.TrimRight(base, " "))] {
		s = "_" + s
	}
	s = shorten(s, MaxNameBytes)
	s = strings.TrimRight(s, ". ")
	if s == "" {
		return "file"
	}
	return s
}

// invisible reports whether r is a formatting character that is not shown but changes how a name is displayed.
func invisible(r rune) bool {
	switch {
	case r >= 0x200b && r <= 0x200f, // zero-width space/joiners, LRM, RLM
		r >= 0x202a && r <= 0x202e, // bidirectional embeddings and overrides
		r >= 0x2060 && r <= 0x2069, // word joiner, invisible operators, bidirectional isolates
		r == 0xfeff, r == 0x061c, r == 0x00ad:
		return true
	}
	return false
}

// splitExt splits name into the base and the extension (with its dot). A leading dot does not start an extension.
func splitExt(name string) (base, ext string) {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 || i == len(name)-1 {
		return name, ""
	}
	return name[:i], name[i:]
}

// shorten cuts s to at most max bytes at a character boundary, keeping a short extension.
func shorten(s string, max int) string {
	if len(s) <= max {
		return s
	}
	base, ext := splitExt(s)
	if len(ext) > maxExtBytes {
		base, ext = s, ""
	}
	return cutUTF8(base, max-len(ext)) + ext
}

// cutUTF8 returns the longest prefix of s of at most n bytes that ends at a character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// NumberedName returns the name to try for the n-th attempt (n >= 2): "name (n).ext".
func NumberedName(name string, n int) string {
	base, ext := splitExt(name)
	return base + " (" + strconv.Itoa(n) + ")" + ext
}
