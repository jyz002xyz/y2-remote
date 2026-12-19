package main

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

// usedMessages returns the message keys passed as string constants to c.tr / c.trf in the non-test sources.
func usedMessages(t *testing.T) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]string{}
	for _, f := range files {
		// i18n.go defines tr/trf (trf passes its key on to tr)
		if strings.HasSuffix(f, "_test.go") || f == "i18n.go" {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "tr" && sel.Sel.Name != "trf") {
				return true
			}
			tv, err := types.Eval(fset, nil, token.NoPos, exprString(t, fset, call.Args[0]))
			if err != nil || tv.Value == nil || tv.Value.Kind() != constant.String {
				t.Errorf("%s: the message passed to %s must be a string constant", fset.Position(call.Pos()), sel.Sel.Name)
				return true
			}
			used[constant.StringVal(tv.Value)] = fset.Position(call.Pos()).String()
			return true
		})
	}
	return used
}

// exprString returns the source text of e (used to evaluate concatenated string literals).
func exprString(t *testing.T, fset *token.FileSet, e ast.Expr) string {
	t.Helper()
	src, err := os.ReadFile(fset.Position(e.Pos()).Filename)
	if err != nil {
		t.Fatal(err)
	}
	return string(src[fset.Position(e.Pos()).Offset:fset.Position(e.End()).Offset])
}

var verbRe = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)

func TestCatalogComplete(t *testing.T) {
	used := usedMessages(t)
	if len(used) < 30 {
		t.Fatalf("found only %d messages; the scanner is broken", len(used))
	}
	for lang, cat := range catalogs {
		for k, pos := range used {
			if v, ok := cat[k]; !ok || strings.TrimSpace(v) == "" {
				t.Errorf("%s: no %s translation for %q", pos, lang, k)
			}
		}
		for k, v := range cat {
			if _, ok := used[k]; !ok {
				t.Errorf("%s: unused translation %q", lang, k)
			}
			if a, b := verbRe.FindAllString(k, -1), verbRe.FindAllString(v, -1); !slices.Equal(a, b) {
				t.Errorf("%s: format verbs differ for %q: %v vs %v", lang, k, a, b)
			}
		}
	}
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

func TestDetectLang(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, "en"},
		{map[string]string{"LANG": "C.UTF-8"}, "en"},
		{map[string]string{"LANG": "POSIX"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8"}, "ja"},
		{map[string]string{"LANG": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "fr_FR.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LC_MESSAGES": "ja_JP.UTF-8"}, "ja"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LC_ALL": "C"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LC_ALL": "en_US.UTF-8"}, "en"},
		{map[string]string{"LANG": "en_US.UTF-8", "LANGUAGE": "ja:en"}, "ja"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LANGUAGE": "en"}, "en"},
		{map[string]string{"LANG": "ja_JP.UTF-8", "LANGUAGE": "de:fr"}, "ja"},
		// LANGUAGE is ignored when the locale is C, as gettext does
		{map[string]string{"LANG": "C", "LANGUAGE": "ja"}, "en"},
		{map[string]string{"LANG": "ja_JP@modifier"}, "ja"},
	}
	for _, tc := range cases {
		got := detectLang(func(k string) string { return tc.env[k] })
		if got != tc.want {
			t.Errorf("%v: got %s, want %s", tc.env, got, tc.want)
		}
	}
}

func TestTranslateFallsBackToEnglish(t *testing.T) {
	c := &cli{lang: "ja"}
	if got := c.tr("A message without a translation"); got != "A message without a translation" {
		t.Fatalf("fallback: %q", got)
	}
	if got := c.trf("Connected clients: %d", 3); got != "接続中の端末: 3" {
		t.Fatalf("ja: %q", got)
	}
	c.lang = "en"
	if got := c.trf("Connected clients: %d", 3); got != "Connected clients: 3" {
		t.Fatalf("en: %q", got)
	}
}
