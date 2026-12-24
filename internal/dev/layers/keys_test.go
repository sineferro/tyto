// SPDX-License-Identifier: BSD-3-Clause

package layers

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sineferro/roost/platform/profile"
)

const module = "github.com/sineferro/tyto"

// library is the module of the roost and what fills and reads it. relative names its packages library/...,
// such as roost/platform.
const library = "roost"

// relative is the name of a package within its module, roost's with "roost/" before it, or "" for one of neither module.
func relative(imported string) string {
	if to, ok := strings.CutPrefix(imported, module+"/"); ok {
		return to
	}
	if to, ok := strings.CutPrefix(imported, "github.com/sineferro/"); ok && within(to, library) {
		return to
	}
	return ""
}

// within reports whether pkg is layer or below it, both module-relative.
func within(pkg, layer string) bool { return pkg == layer || strings.HasPrefix(pkg, layer+"/") }

// A key of a family that nothing of a node reads would be listed by its status as in force, and do nothing. The compiler's own
// resolution of each name is the evidence, so there is no list to keep. It is of a type's field, not of a path: a key that the
// BMC and a relay both have is read where it is read for one.
func TestFamilyKeysAreRead(t *testing.T) {
	read := nodeReads(t)
	for _, key := range unread(reflect.TypeFor[profile.Profile](), read) {
		t.Errorf("a family may state %s, and no code of a node reads it: serve it, or have servable in node/blueprint set it "+
			"aside with a remark", key)
	}
}

// nodeReads are the fields that a node reads: what the packages of this module that make up one read, and what each function
// of roost that they name reads itself, or by a method of its own type. What roost reads beyond that, as its checks read every
// key, is no use of a key.
func nodeReads(t *testing.T) map[string]bool {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles", module+"/node")
	cmd.Stderr = os.Stderr
	list, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	type listed struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
	}
	var own, roosts []listed
	exports := map[string]string{}
	for d := json.NewDecoder(strings.NewReader(string(list))); ; {
		var p listed
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		switch to := relative(p.ImportPath); {
		case within(to, library):
			roosts = append(roosts, p)
		case to != "":
			own = append(own, p)
		}
	}
	fset := token.NewFileSet()
	compiled := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	resolved := func(p listed) ([]*ast.File, *types.Info) {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		return files, resolve(t, p.ImportPath, fset, files, compiled)
	}
	read, called := map[string]bool{}, []string(nil)
	for _, p := range own {
		files, info := resolved(p)
		for _, fn := range readers(files, info) {
			maps.Copy(read, fn.fields)
		}
		for _, obj := range info.Uses {
			if f, ok := obj.(*types.Func); ok {
				called = append(called, f.FullName())
			}
		}
	}
	theirs := map[string]reader{}
	for _, p := range roosts {
		maps.Copy(theirs, readers(resolved(p)))
	}
	for len(called) > 0 {
		fn := theirs[called[0]]
		delete(theirs, called[0])
		maps.Copy(read, fn.fields)
		called = append(called[1:], fn.methods...)
	}
	return read
}

func resolve(t *testing.T, path string, fset *token.FileSet, files []*ast.File, from types.Importer) *types.Info {
	t.Helper()
	info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := (&types.Config{Importer: from}).Check(path, fset, files, info); err != nil {
		t.Fatal(err)
	}
	return info
}

// reader is what a function reads itself: fields, as <package>.<type>.<field>, and the methods of its own type that it calls.
type reader struct {
	fields  map[string]bool
	methods []string
}

// readers are the functions by their full names, and by "" what is in none. An assignment to a field is no read of it, nor of
// the structs that hold it.
func readers(files []*ast.File, info *types.Info) map[string]reader {
	out := map[string]reader{}
	for _, f := range files {
		for _, decl := range f.Decls {
			name, own := "", ""
			if fn, ok := decl.(*ast.FuncDecl); ok {
				obj := info.Defs[fn.Name].(*types.Func)
				name = obj.FullName()
				if to := obj.Signature().Recv(); to != nil {
					own = named(to.Type())
				}
			}
			r := out[name]
			if r.fields == nil {
				r.fields = map[string]bool{}
			}
			assigned := map[ast.Expr]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.AssignStmt:
					for _, to := range n.Lhs {
						for sel, ok := to.(*ast.SelectorExpr); ok; sel, ok = sel.X.(*ast.SelectorExpr) {
							assigned[sel] = true
						}
					}
				case *ast.SelectorExpr:
					s := info.Selections[n]
					if s == nil {
						return true
					}
					switch of := named(s.Recv()); {
					case s.Kind() == types.FieldVal && of != "" && !assigned[n]:
						r.fields[of+"."+s.Obj().Name()] = true
					case s.Kind() == types.MethodVal && of != "" && of == own:
						r.methods = append(r.methods, s.Obj().(*types.Func).FullName())
					}
				}
				return true
			})
			out[name] = r
		}
	}
	return out
}

// named is the name of t, or of what it points to, as <package>.<type> without type arguments, "" where it has none.
func named(t types.Type) string {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	return n.Obj().Pkg().Path() + "." + n.Obj().Name()
}

// unread are the keys that a file read into root may hold and read lacks, each by the pointer it is first met at.
func unread(root reflect.Type, read map[string]bool) []string {
	var out []string
	seen := map[reflect.Type]bool{}
	var walk func(at string, of reflect.Type)
	walk = func(at string, of reflect.Type) {
		switch of.Kind() {
		case reflect.Map:
			walk(at+"/*", of.Elem())
		case reflect.Slice, reflect.Pointer:
			walk(at, of.Elem())
		case reflect.Struct:
			if seen[of] {
				return
			}
			seen[of] = true
			for f := range of.Fields() {
				key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
				// A generic type's name holds its arguments, which named leaves out.
				name, _, _ := strings.Cut(of.Name(), "[")
				if key != "" && !read[of.PkgPath()+"."+name+"."+f.Name] {
					out = append(out, at+"/"+key)
				}
				walk(at+"/"+key, f.Type)
			}
		}
	}
	walk("", root)
	return out
}

// A field counts as read by the function that reads it, and not where it is only set or only copied with its struct. A method
// is followed to the others of its type alone.
func TestReaders(t *testing.T) {
	const src = `package p
type T struct { Read, Set, Copied, Tested, Kept int; In In }
type In struct { Deep, Reset int }
func (t *T) Get() int { return t.Read + t.In.Deep + t.In.get() + t.more() }
func (t T) more() int { return 0 }
func (in In) get() int { return 0 }
func Clear(t T) T { t.Set = 0; t.In.Reset = 0; if t.Tested > t.more() { t.Tested = 0 }; return t }
var kept = T{Copied: 1}.Kept
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for name, r := range readers([]*ast.File{f}, resolve(t, "p", fset, []*ast.File{f}, nil)) {
		if all := slices.Concat(slices.Sorted(maps.Keys(r.fields)), r.methods); len(all) > 0 {
			got[name] = all
		}
	}
	want := map[string][]string{"(*p.T).Get": {"p.In.Deep", "p.T.In", "p.T.Read", "(p.T).more"}, "p.Clear": {"p.T.Tested"},
		"": {"p.T.Kept"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("reads %v, want %v", got, want)
	}
}

// A key is unread wherever it lies, by the names a file has for the way to it.
func TestUnread(t *testing.T) {
	type leaf struct {
		A int `yaml:"a"`
		B int `yaml:"b,omitempty"`
	}
	type file struct {
		Value  profile.Value[leaf]            `yaml:"value"`
		Leaves map[string]profile.Value[bool] `yaml:"leaves"`
	}
	const at = "github.com/sineferro/roost/platform/profile.Value"
	here := reflect.TypeFor[leaf]().PkgPath()
	read := map[string]bool{at + ".V": true, at + ".From": true, here + ".leaf.A": true, here + ".file.Value": true}
	if got, want := unread(reflect.TypeFor[file](), read), []string{"/value/value/b", "/leaves"}; !slices.Equal(got, want) {
		t.Errorf("unread %q, want %q", got, want)
	}
}
