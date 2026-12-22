package conv

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The license of the Mozc dictionary files (web/dict/LICENSE-mozc-dictionary.txt, a verbatim copy checked by
// scripts/dict-ja/build.sh) is reproduced in full in NOTICE, and the dictionary in web/dict is the one NOTICE and
// build.sh name (one file, with the fingerprint name).
func TestNoticeHasTheDictionaryLicense(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	lic, err := os.ReadFile(filepath.Join(root, "web", "dict", "LICENSE-mozc-dictionary.txt"))
	if err != nil {
		t.Fatal(err)
	}
	notice, err := os.ReadFile(filepath.Join(root, "NOTICE"))
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimRight(string(lic), "\n")
	for _, want := range []string{"Copyright 2010-2018, Google Inc.", "Nara Institute of Science", "ICOT Free Software", "NO WARRANTY"} {
		if !strings.Contains(text, want) {
			t.Fatalf("LICENSE-mozc-dictionary.txt has no %q", want)
		}
	}
	if !strings.Contains(string(notice), text) {
		t.Fatal("NOTICE does not contain web/dict/LICENSE-mozc-dictionary.txt verbatim")
	}
	build, err := os.ReadFile(filepath.Join(root, "scripts", "dict-ja", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`MOZC_COMMIT=([0-9a-f]{40})`).FindSubmatch(build)
	if m == nil || !strings.Contains(string(notice), string(m[1])) {
		t.Fatalf("NOTICE does not name the Mozc commit of build.sh (%s)", m)
	}
	names, err := filepath.Glob(filepath.Join(root, "web", "dict", "ja.*.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(names) != 1 || !NameRE.MatchString(filepath.Base(names[0])) {
		t.Fatalf("web/dict should hold one dictionary with the fingerprint name: %v", names)
	}
}
