package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	iniBlock  = regexp.MustCompile("(?ms)^ *```ini\n(.*?)^ *```")
	allowLine = regexp.MustCompile(`(?m)^ *allow-network *=.*$`)
)

// docExample checks an example of gateway.conf from a document. What the machine running the test lacks (Tailscale and
// the certificate) is replaced, so that the certificate is the only thing left to complain about.
func docExample(t *testing.T, body string) (problem string) {
	t.Helper()
	conf := filepath.Join(t.TempDir(), "gateway.conf")
	if err := os.WriteFile(conf, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"check-config", "-config", conf, "-tls-cert", "/nonexistent/c.pem", "-tls-key", "/nonexistent/k.pem"}
	has := func(key string) bool { return regexp.MustCompile(`(?m)^ *` + key + ` *=`).MatchString(body) }
	switch {
	case has("allow-network") && !has("also-listen"): // for the lines that are shown on their own
		args = append(args, "-listen", "network:18471")
	case has("also-listen"):
		args = append(args, "-listen", "100.64.255.254:18471")
	default:
		args = append(args, "-listen", "127.0.0.1:18471")
	}
	if has("ice-ip") {
		args = append(args, "-ice-ip", "127.0.0.1")
	}
	if !has("rp-id") {
		args = append(args, "-rp-id", "example.net", "-allow-host", "host1.example.net")
	}
	out, code, stderr := runMain(t, args...)
	var v checkOutput
	if err := json.Unmarshal(out, &v); err != nil {
		return "refused: " + stderr
	}
	if code != 1 || !strings.Contains(v.Error, "/nonexistent/c.pem") {
		return v.Error
	}
	return ""
}

// The examples in the documents are copied as they are: each must be a file the gateway accepts
func TestDocumentExamples(t *testing.T) {
	files, err := filepath.Glob("../../../docs/*.md")
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, "../../../README.md", "../../../README.ja.md")
	n := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range iniBlock.FindAllStringSubmatchIndex(string(b), -1) {
			body := string(b[m[2]:m[3]])
			if !regexp.MustCompile(`(?m)^ *(rp-id|allow-network) *=`).MatchString(body) { // another file, such as a unit
				continue
			}
			examples := []string{body}
			if ls := allowLine.FindAllString(body, -1); len(ls) > 1 { // one of several to choose from
				examples = ls
			}
			for _, e := range examples {
				n++
				if p := docExample(t, e); p != "" {
					t.Errorf("%s:%d: %s\n%s", filepath.Base(f), strings.Count(string(b[:m[0]]), "\n")+1, p, e)
				}
			}
		}
	}
	if n < 10 {
		t.Errorf("only %d examples found", n)
	}
	// The mistake this test is for: a comment after a value
	if docExample(t, "allow-network = 192.168.1.0/24 if:enp3s0  # wired\n") == "" {
		t.Error("a comment after a value was accepted")
	}
	if docExample(t, "rp-id = example.net\nno-such-key = 1\n") == "" {
		t.Error("an unknown key was accepted")
	}
}
