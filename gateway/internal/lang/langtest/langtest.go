// Package langtest checks the translations of a command (tests only).
package langtest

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

	"github.com/jyz002xyz/y2-remote/gateway/internal/lang"
)

var verbRe = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z%]`)

// Complete checks that every message passed as a string constant to a method of the given names, in the non-test
// sources of the current directory, has a translation with the same verbs, and that no translation is unused. least is
// the number of messages below which the scan itself must be broken. Sources named in skip are not read.
func Complete(t *testing.T, cats lang.Catalogs, least int, methods, skip []string) {
	t.Helper()
	used := messages(t, methods, skip)
	if len(used) < least {
		t.Fatalf("found only %d messages; the scanner is broken", len(used))
	}
	for name, cat := range cats {
		for k, pos := range used {
			if v, ok := cat[k]; !ok || strings.TrimSpace(v) == "" {
				t.Errorf("%s: no %s translation for %q", pos, name, k)
			}
		}
		for k, v := range cat {
			if _, ok := used[k]; !ok {
				t.Errorf("%s: unused translation %q", name, k)
			}
			if a, b := verbRe.FindAllString(k, -1), verbRe.FindAllString(v, -1); !slices.Equal(a, b) {
				t.Errorf("%s: format verbs differ for %q: %v vs %v", name, k, a, b)
			}
		}
	}
}

func messages(t *testing.T, methods, skip []string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || slices.Contains(skip, f) {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || !slices.Contains(methods, sel.Sel.Name) {
				return true
			}
			a := call.Args[0]
			tv, err := types.Eval(fset, nil, token.NoPos, string(src[fset.Position(a.Pos()).Offset:fset.Position(a.End()).Offset]))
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
