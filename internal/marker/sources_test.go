// SPDX-License-Identifier: BSD-3-Clause

package marker_test

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const root = "github.com/sineferro/tyto"

// ownsToolText is the one file outside the marker's package that decodes a marker's tool member, only to see it is there.
const ownsToolText = "internal/format/capdir/check.go"

// toolName says whether e is marker.<Tool>.Name().
func toolName(e ast.Node) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	name, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || name.Sel.Name != "Name" {
		return false
	}
	tool, ok := name.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := tool.X.(*ast.Ident)
	return ok && pkg.Name == "marker"
}

func holdsToolName(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool { found = found || toolName(n); return !found })
	return found
}

// spellings lists where a file decodes a marker's tool member into an unnamed struct, or compares text with a tool's name.
func spellings(f *ast.File) []token.Pos {
	var at []token.Pos
	named := map[*ast.StructType]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			if s, ok := n.Type.(*ast.StructType); ok {
				named[s] = true
			}
		case *ast.StructType:
			for _, field := range n.Fields.List {
				if !named[n] && field.Tag != nil && strings.Contains(field.Tag.Value, `json:"tool"`) {
					at = append(at, n.Pos())
				}
			}
		case *ast.BinaryExpr:
			if (n.Op == token.EQL || n.Op == token.NEQ) && (toolName(n.X) || toolName(n.Y)) {
				at = append(at, n.Pos())
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" && slices.ContainsFunc(n.Args, holdsToolName) {
					at = append(at, n.Pos())
				}
			}
		}
		return true
	})
	return at
}

func TestSpellings(t *testing.T) {
	for name, c := range map[string]struct {
		src  string
		want int
	}{
		"a tool member decoded from a line":    {`var m struct{ Tool string ` + "`json:\"tool\"`" + ` }`, 1},
		"a comparison":                         {`var _ = c.Tool != marker.Capture.Name()`, 1},
		"a prefix test":                        {`var _ = strings.HasPrefix(m, marker.Fixtures.Name())`, 1},
		"a named type for a file's own format": {`type Capture struct{ Tool string ` + "`json:\"tool\"`" + ` }`, 0},
		"a write":                              {`var _ = capdir.Capture{Tool: marker.Fixtures.Name()}`, 0},
		"a call to the marker":                 {`var _ = marker.Sanitize.Made(data)`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\n"+c.src, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(spellings(f)); got != c.want {
				t.Errorf("%d spellings, want %d", got, c.want)
			}
		})
	}
}

// Only the marker's package reads a tool from a marker or compares text with a tool's name.
func TestNoSpellings(t *testing.T) {
	out, err := exec.Command("go", "list", "-e", "-json", root+"/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var pkg struct {
			ImportPath, Dir         string
			GoFiles, IgnoredGoFiles []string
		}
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if pkg.ImportPath == root+"/internal/marker" || strings.HasPrefix(pkg.ImportPath, root+"/internal/marker/") {
			continue
		}
		for _, name := range slices.Concat(pkg.GoFiles, pkg.IgnoredGoFiles) {
			path := filepath.Join(pkg.Dir, name)
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			read++
			if strings.HasSuffix(filepath.ToSlash(path), ownsToolText) || strings.HasSuffix(name, "_test.go") {
				continue
			}
			for _, pos := range spellings(f) {
				t.Errorf("%s spells a tool's text; ask internal/marker instead", fset.Position(pos))
			}
		}
	}
	if read == 0 {
		t.Fatal("no file was read")
	}
}
