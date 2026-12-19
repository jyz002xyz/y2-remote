package settings

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jyz002xyz/y2-remote/gateway/internal/server"
	"github.com/jyz002xyz/y2-remote/ipc"
)

func TestParseAndFormatSize(t *testing.T) {
	good := map[string]int64{"0": 0, "1024": 1024, "1KiB": 1 << 10, "32MiB": 32 << 20, "4GiB": 4 << 30, "1536KiB": 1536 << 10, "7B": 7}
	for v, want := range good {
		if got, err := ParseSize(v); err != nil || got != want {
			t.Errorf("%s: %d %v", v, got, err)
		}
	}
	for _, v := range []string{"", "1.5MiB", "-1", "1 MiB", "1mb", "1KB", "MiB", "1MiBs", "99999999999999999999", "9999999999GiB"} {
		if _, err := ParseSize(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
	for n, want := range map[int64]string{1 << 20: "1MiB", 1536 << 10: "1536KiB", 1 << 30: "1GiB", 1000: "1000B", 16 << 30: "16GiB"} {
		if got := FormatSize(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
	if r, err := ParseRate("8MiB/s"); err != nil || r != 8<<20 {
		t.Errorf("rate %d %v", r, err)
	}
	if r, err := ParseRate("8MiB"); err != nil || r != 8<<20 {
		t.Errorf("rate without /s %d %v", r, err)
	}
}

func TestParseKinds(t *testing.T) {
	for v, want := range map[string][]string{"none": {}, "file,text": {"text", "file"}, " image , text ": {"text", "image"},
		"text,image,file": {"text", "image", "file"}} {
		got, err := ParseKinds(v)
		if err != nil || !reflect.DeepEqual(got, want) || got == nil {
			t.Errorf("%q: %v %v", v, got, err)
		}
	}
	for _, v := range []string{"", "text,", "html", "text,text", "none,text", "Text"} {
		if _, err := ParseKinds(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
	if FormatKinds(nil) != "none" || FormatKinds([]string{"text", "file"}) != "text,file" {
		t.Error("FormatKinds")
	}
}

func TestClipItemRanges(t *testing.T) {
	cases := []struct {
		key, val string
		ok       bool
		norm     string
	}{
		{"clipboard-to-host", "file,text", true, "text,file"},
		{"clipboard-to-client", "none", true, "none"},
		{"clipboard-to-client", "", false, ""},
		{"clipboard-max-text", "1KiB", true, "1KiB"},
		{"clipboard-max-text", "1023", false, ""},
		{"clipboard-max-text", "16384KiB", true, "16MiB"},
		{"clipboard-max-text", "17MiB", false, ""},
		{"clipboard-max-image", "63KiB", false, ""},
		{"clipboard-max-image", "256MiB", true, "256MiB"},
		{"clipboard-max-file", "4GiB", true, "4GiB"},
		{"clipboard-max-file", "4097MiB", false, ""},
		{"clipboard-max-files", "100", true, "100"},
		{"clipboard-max-files", "101", false, ""},
		{"clipboard-max-files", "0", false, ""},
		{"clipboard-max-total", "16GiB", true, "16GiB"},
		{"clipboard-max-total", "17GiB", false, ""},
		{"clipboard-rate", "256KiB", true, "256KiB/s"},
		{"clipboard-rate", "255KiB/s", false, ""},
		{"clipboard-rate", "101MiB/s", false, ""},
	}
	for _, c := range cases {
		n, err := itemByKey[c.key].norm(c.val)
		if (err == nil) != c.ok || (c.ok && n != c.norm) {
			t.Errorf("%s=%q: %q %v", c.key, c.val, n, err)
		}
	}
	// The defaults are valid and equal the built-in policy
	d := ClipDefaults()
	p, err := ClipPolicyFrom(func(k string) string { return d[k] })
	if err != nil || !reflect.DeepEqual(p, server.DefaultClipPolicy) {
		t.Fatalf("defaults: %+v %v", p, err)
	}
	for _, k := range ClipKeys {
		if err := ValidateValue(k, d[k]); err != nil {
			t.Errorf("%s default: %v", k, err)
		}
	}
}

// Clipboard settings are applied without a restart, and an empty direction is written as none
func TestSetClipboardLive(t *testing.T) {
	e := newEnv(t, "", nil)
	resp := e.m.Set(ch("clipboard-to-client=none", "clipboard-max-file=1GiB", "clipboard-rate=1MiB"), false, "t")
	if resp.Error != "" || resp.After != nil {
		t.Fatalf("%+v", resp)
	}
	if got := e.read(); !strings.Contains(got, "clipboard-to-client = none\n") || !strings.Contains(got, "clipboard-rate = 1MiB/s\n") {
		t.Fatalf("settings file:\n%s", got)
	}
	l := e.applier.last.Clip
	if len(l.ToClient) != 0 || l.ToClient == nil || len(l.ToHost) != 3 || l.MaxFile != 1<<30 || l.Rate != 1<<20 {
		t.Fatalf("not applied: %+v", l)
	}
	if err := l.Validate(); err != nil {
		t.Fatal(err)
	}
	r := e.m.Validate(ch("clipboard-to-host=html"))
	if r.OK || !strings.Contains(errorText(r), "clipboard-to-host") {
		t.Fatalf("invalid kind accepted: %+v", r)
	}
	// the live policy is limited to what ipc allows
	if l.MaxFile > ipc.MaxClipFile {
		t.Fatal("out of range")
	}
}
