// SPDX-License-Identifier: BSD-3-Clause

package node

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/statekey"
	"github.com/sineferro/tyto/machine"
)

// reasonWords are the reasons that the sources in dir, the node's or the operator API's own, give a refusal with, by the call
// that names them. The API's carries the machine's constraint too, which is no literal.
func reasonWords(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no sources: %v", err)
	}
	var words []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) == 0 {
				return true
			}
			if fun := types.ExprString(c.Fun); strings.TrimPrefix(fun, "operator.") != "Conflict" &&
				strings.TrimPrefix(fun, "operator.") != "Invalid" {
				return true
			}
			lit, ok := c.Args[0].(*ast.BasicLit)
			if !ok {
				if arg := types.ExprString(c.Args[0]); arg != "r.Constraint" {
					t.Errorf("%s: the reason %s is not a literal", f, arg)
				}
				return true
			}
			w, _ := strconv.Unquote(lit.Value)
			words = append(words, w)
			return true
		})
	}
	return words
}

// answeredWords are the reasons that the operator API can give: those that the sources name, what it says where nothing names a
// word, and the constraints that a machine names to an act of the operator.
func answeredWords(t *testing.T) []string {
	t.Helper()
	words := append(reasonWords(t, "."), reasonWords(t, "../operator")...)
	if len(words) < 20 {
		t.Fatalf("only %d reasons found: %v", len(words), words)
	}
	words = append(words, "read-only", "busy", "graphql-off", "bad-body", "bad-request", "conflict", "guest-console",
		"not-running",
		"absent", statekey.ACOff, machine.InTransition, machine.TooManyNumbers, machine.BaselineFrozen, machine.LimitOrder,
		machine.LimitRange, machine.AlarmNeeded, statekey.Installing, statekey.Applying, statekey.FaultDark)
	slices.Sort(words)
	return slices.Compact(words)
}

func TestReasonWords(t *testing.T) {
	t.Parallel()
	t.Run("every reason is a word of the form, and the guide's table holds exactly the words of the code", func(t *testing.T) {
		words := answeredWords(t)
		form := regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)
		for _, w := range words {
			if !form.MatchString(w) {
				t.Errorf("the reason %q is not a short lower-case hyphenated word", w)
			}
		}
		guide, err := os.ReadFile("../docs/guides/operator.md")
		if err != nil {
			t.Fatal(err)
		}
		var documented []string
		_, section, _ := strings.Cut(string(guide), "\n## Errors")
		section, _, _ = strings.Cut(section, "\n## Where to go next")
		for _, m := range regexp.MustCompile("(?m)^\\| `([a-z-]+)` \\|").FindAllStringSubmatch(section, -1) {
			documented = append(documented, m[1])
		}
		slices.Sort(documented)
		if !slices.Equal(words, documented) {
			t.Errorf("the guide's table of reasons is\n%v\nand the code's words are\n%v", documented, words)
		}
	})
	t.Run("the calls of the API's document list exactly the words of the code", func(t *testing.T) {
		words := answeredWords(t)
		document, err := os.ReadFile("../docs/reference/operator-api.json")
		if err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, m := range regexp.MustCompile("\\\\n- `([a-z-]+)`: ").FindAllStringSubmatch(string(document), -1) {
			listed = append(listed, m[1])
		}
		slices.Sort(listed)
		if listed = slices.Compact(listed); !slices.Equal(words, listed) {
			t.Errorf("the document's reasons are\n%v\nand the code's words are\n%v", listed, words)
		}
	})
}
