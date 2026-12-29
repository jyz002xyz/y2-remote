package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/jyz002xyz/y2-remote/gateway/internal/lang/langtest"
)

func TestCatalogComplete(t *testing.T) {
	// i18n.go defines tr and trf
	langtest.Complete(t, catalogs, 30, []string{"tr", "trf"}, []string{"i18n.go"})
}

// TestSourcesAreEnglish checks that no Japanese remains in the sources except in the catalog file.
func TestSourcesAreEnglish(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if f == "messages_ja.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, r := range line {
				if unicode.In(r, unicode.Hiragana, unicode.Katakana, unicode.Han) {
					// the Japanese answer "yes" in a test case is input data
					if f == "main_test.go" || f == "i18n_test.go" {
						break
					}
					t.Errorf("%s:%d: Japanese text outside the catalog: %s", f, i+1, strings.TrimSpace(line))
					break
				}
			}
		}
	}
}

func TestTranslateFallsBackToEnglish(t *testing.T) {
	c := &cli{lang: "ja"}
	if got := c.tr("A message without a translation"); got != "A message without a translation" {
		t.Fatalf("fallback: %q", got)
	}
	if got := c.trf("Connected clients: %d", 3); got != "接続中のデバイス: 3" {
		t.Fatalf("ja: %q", got)
	}
	c.lang = "en"
	if got := c.trf("Connected clients: %d", 3); got != "Connected clients: 3" {
		t.Fatalf("en: %q", got)
	}
}
