package settings

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/ipc"
)

// Clipboard sharing settings (docs/CLIPBOARD.md section 3). They are server settings applied without a restart.
//
// Value syntax:
//   - directions (clipboard-to-host, clipboard-to-client): a comma-separated list of text, image, file, or none to turn
//     the direction off. Normalized to the canonical order (text,image,file)
//   - sizes: an integer with an optional binary unit B, KiB, MiB or GiB (no unit means bytes), e.g. 32MiB, 1536KiB.
//     Normalized to the largest unit that divides the value exactly
//   - the rate: a size per second, written with or without /s (8MiB/s, 8MiB)

// KindsNone is the value that turns a direction off.
const KindsNone = "none"

// Ranges of the clipboard settings
const (
	MinClipText  = 1 << 10
	MinClipImage = 64 << 10
	MinClipFile  = 1 << 20
	MinClipTotal = 1 << 20
)

// size units, largest first
var sizeUnits = []struct {
	name string
	n    int64
}{{"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}, {"B", 1}}

var sizeRE = regexp.MustCompile(`^([0-9]{1,20})(B|KiB|MiB|GiB)?$`)

// ParseSize reads a size such as 32MiB, 1536KiB, 4GiB or 1048576 (bytes).
func ParseSize(v string) (int64, error) {
	m := sizeRE.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0, fmt.Errorf("write a size as an integer with B, KiB, MiB or GiB (e.g. 32MiB): %q", v)
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("size is too large: %q", v)
	}
	mult := int64(1)
	for _, u := range sizeUnits {
		if u.name == m[2] {
			mult = u.n
		}
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("size is too large: %q", v)
	}
	return n * mult, nil
}

// FormatSize writes a size with the largest unit that divides it exactly (FormatSize(1<<20) = "1MiB").
func FormatSize(n int64) string {
	for _, u := range sizeUnits {
		if n != 0 && n%u.n == 0 {
			return strconv.FormatInt(n/u.n, 10) + u.name
		}
	}
	return strconv.FormatInt(n, 10) + "B"
}

// FormatRate writes a rate in bytes per second (FormatRate(8<<20) = "8MiB/s").
func FormatRate(n int64) string { return FormatSize(n) + "/s" }

// ParseRate reads a rate such as 8MiB/s or 8MiB (bytes per second).
func ParseRate(v string) (int64, error) {
	return ParseSize(strings.TrimSuffix(strings.TrimSpace(v), "/s"))
}

func normSize(lo, hi int64) func(string) (string, error) {
	return func(v string) (string, error) {
		n, err := ParseSize(v)
		if err != nil {
			return "", err
		}
		if n < lo || n > hi {
			return "", fmt.Errorf("must be from %s to %s (%s)", FormatSize(lo), FormatSize(hi), v)
		}
		return FormatSize(n), nil
	}
}

func normRate(v string) (string, error) {
	n, err := ParseRate(v)
	if err != nil {
		return "", err
	}
	if n < ipc.MinClipRate || n > ipc.MaxClipRate {
		return "", fmt.Errorf("must be from %s to %s (%s)", FormatRate(ipc.MinClipRate), FormatRate(ipc.MaxClipRate), v)
	}
	return FormatRate(n), nil
}

func normInt(lo, hi int) func(string) (string, error) {
	return func(v string) (string, error) {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < lo || n > hi {
			return "", fmt.Errorf("must be an integer from %d to %d (%q)", lo, hi, v)
		}
		return strconv.Itoa(n), nil
	}
}

// ParseKinds reads a direction setting: none, or a comma-separated list of text, image and file. It returns the
// kinds in the canonical order (an empty, non-nil list for none).
func ParseKinds(v string) ([]string, error) {
	v = strings.TrimSpace(v)
	if v == KindsNone {
		return []string{}, nil
	}
	if v == "" {
		return nil, errors.New("write none to turn this direction off, or a list of text, image, file")
	}
	seen := map[string]bool{}
	for _, k := range strings.Split(v, ",") {
		k = strings.TrimSpace(k)
		if !ipc.IsClipKind(k) {
			return nil, fmt.Errorf("write none, or a comma-separated list of text, image, file (%q)", k)
		}
		if seen[k] {
			return nil, fmt.Errorf("%s is listed more than once", k)
		}
		seen[k] = true
	}
	out := []string{}
	for _, k := range ipc.ClipKinds {
		if seen[k] {
			out = append(out, k)
		}
	}
	return out, nil
}

// FormatKinds writes a list of kinds as a setting value (none for an empty list).
func FormatKinds(kinds []string) string {
	if len(kinds) == 0 {
		return KindsNone
	}
	return strings.Join(kinds, ",")
}

func normKinds(v string) (string, error) {
	k, err := ParseKinds(v)
	if err != nil {
		return "", err
	}
	return FormatKinds(k), nil
}

// ClipDefaults are the default values (flag defaults) of the clipboard settings.
func ClipDefaults() map[string]string {
	p := server.DefaultClipPolicy
	return map[string]string{
		"clipboard-to-host":   FormatKinds(p.ToHost),
		"clipboard-to-client": FormatKinds(p.ToClient),
		"clipboard-max-text":  FormatSize(p.MaxText),
		"clipboard-max-image": FormatSize(p.MaxImage),
		"clipboard-max-file":  FormatSize(p.MaxFile),
		"clipboard-max-files": strconv.Itoa(p.MaxFiles),
		"clipboard-max-total": FormatSize(p.MaxTotal),
		"clipboard-rate":      FormatRate(p.Rate),
	}
}

// ClipKeys are the clipboard settings in display order.
var ClipKeys = []string{"clipboard-to-host", "clipboard-to-client", "clipboard-max-text", "clipboard-max-image",
	"clipboard-max-file", "clipboard-max-files", "clipboard-max-total", "clipboard-rate"}

// ClipPolicyFrom builds the server's clipboard policy from setting values (get returns the value of a key). Invalid
// values give an error naming the setting.
func ClipPolicyFrom(get func(string) string) (ipc.ClipPolicy, error) {
	var p ipc.ClipPolicy
	var err error
	field := func(key string, f func(string) error) {
		if err != nil {
			return
		}
		if _, e := itemByKey[key].norm(get(key)); e != nil {
			err = fmt.Errorf("%s: %w", key, e)
			return
		}
		if e := f(get(key)); e != nil {
			err = fmt.Errorf("%s: %w", key, e)
		}
	}
	field("clipboard-to-host", func(v string) (e error) { p.ToHost, e = ParseKinds(v); return })
	field("clipboard-to-client", func(v string) (e error) { p.ToClient, e = ParseKinds(v); return })
	field("clipboard-max-text", func(v string) (e error) { p.MaxText, e = ParseSize(v); return })
	field("clipboard-max-image", func(v string) (e error) { p.MaxImage, e = ParseSize(v); return })
	field("clipboard-max-file", func(v string) (e error) { p.MaxFile, e = ParseSize(v); return })
	field("clipboard-max-files", func(v string) (e error) { p.MaxFiles, e = strconv.Atoi(strings.TrimSpace(v)); return })
	field("clipboard-max-total", func(v string) (e error) { p.MaxTotal, e = ParseSize(v); return })
	field("clipboard-rate", func(v string) (e error) { p.Rate, e = ParseRate(v); return })
	if err != nil {
		return ipc.ClipPolicy{}, err
	}
	if e := p.Validate(); e != nil {
		return ipc.ClipPolicy{}, e
	}
	return p, nil
}
