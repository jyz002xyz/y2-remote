// Package keylayout finds the host's keyboard layout from GNOME's input source settings
// (org.gnome.desktop.input-sources), so the gateway can convert characters into the right keys when host-layout is
// not configured.
//
// The input source in use is the first entry of mru-sources (GNOME keeps the current one first), or the first entry
// of sources. Its layout:
//   - ('xkb', 'jp') or ('xkb', 'us+dvorak'): the xkb layout itself
//   - ('ibus', 'xkb:jp::jpn'): IBus's xkb engines carry the layout in the name
//   - another IBus engine (anthy, mozc-jp, ...): the engine types through the keyboard layout of the xkb input source,
//     so the first xkb entry of sources is used
//
// Layout names are normalized for the gateway: "jp" for jp and its PC-compatible variants (106, OADG109A), "us" for
// plain us. Anything else (gb, de, us+dvorak, jp+kana, ...) is returned as the xkb name, which the gateway reports as
// unsupported.
package keylayout

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// Source is one GNOME input source.
type Source struct{ Type, ID string }

// Reader returns the value of a key of org.gnome.desktop.input-sources in GVariant text form (as gsettings prints).
type Reader func(key string) (string, error)

// Gsettings reads the keys with the gsettings command.
func Gsettings(key string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gsettings", "get", "org.gnome.desktop.input-sources", key).Output()
	if err != nil {
		return "", fmt.Errorf("gsettings get %s: %w", key, err)
	}
	return string(out), nil
}

var tupleRE = regexp.MustCompile(`\(\s*'([^']*)'\s*,\s*'([^']*)'\s*\)`)

// ParseSources parses a GVariant a(ss) list such as "[('xkb', 'jp'), ('ibus', 'anthy')]" (or "@a(ss) []").
func ParseSources(s string) []Source {
	var out []Source
	for _, m := range tupleRE.FindAllStringSubmatch(s, -1) {
		out = append(out, Source{Type: m[1], ID: m[2]})
	}
	return out
}

// Detect returns the layout name (see the package comment; empty if it cannot be found) and a short description of
// where it came from, for logs (for example "mru-sources ibus:anthy -> sources xkb:jp").
func Detect(read Reader) (layout, from string, err error) {
	srcs := map[string][]Source{}
	var errs []string
	for _, k := range []string{"mru-sources", "sources"} {
		v, rerr := read(k)
		if rerr != nil {
			errs = append(errs, rerr.Error())
			continue
		}
		srcs[k] = ParseSources(v)
	}
	if len(srcs) == 0 {
		return "", "", fmt.Errorf("cannot read the input sources: %s", strings.Join(errs, "; "))
	}
	key := "mru-sources"
	if len(srcs[key]) == 0 {
		key = "sources"
	}
	if len(srcs[key]) == 0 {
		return "", "", fmt.Errorf("no input sources are configured")
	}
	cur := srcs[key][0]
	from = key + " " + cur.Type + ":" + cur.ID
	switch cur.Type {
	case "xkb":
		return Normalize(cur.ID), from, nil
	case "ibus":
		if l, ok := strings.CutPrefix(cur.ID, "xkb:"); ok {
			// xkb:LAYOUT:VARIANT:LANG
			parts := strings.Split(l, ":")
			id := parts[0]
			if len(parts) > 1 && parts[1] != "" {
				id += "+" + parts[1]
			}
			return Normalize(id), from, nil
		}
		for _, s := range srcs["sources"] {
			if s.Type == "xkb" {
				return Normalize(s.ID), from + " -> sources xkb:" + s.ID, nil
			}
		}
		return "", from, fmt.Errorf("IBus engine %q with no xkb input source to take the layout from", cur.ID)
	}
	return "", from, fmt.Errorf("unknown input source type %q", cur.Type)
}

// Normalize maps an xkb layout name (LAYOUT or LAYOUT+VARIANT) to "jp", "us" or the name itself.
func Normalize(id string) string {
	layout, variant, _ := strings.Cut(id, "+")
	switch {
	case layout == "jp" && (variant == "" || variant == "106" || variant == "OADG109A"):
		return "jp"
	case layout == "us" && variant == "":
		return "us"
	}
	return id
}
